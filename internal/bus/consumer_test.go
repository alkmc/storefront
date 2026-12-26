package bus

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/event"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const (
	// stopGracePeriod is the longest a shutdown may take.
	stopGracePeriod = 15 * time.Second
	// deliveryTimeout covers joining the group.
	deliveryTimeout = 15 * time.Second
)

// TestConsumer_SettlesRecords pins the ack sent for each handler outcome.
func TestConsumer_SettlesRecords(t *testing.T) {
	t.Parallel()
	errDown := errors.New("database down")
	steps := []struct {
		outcome error
		wantAck kgo.AckStatus
	}{
		{outcome: errDown, wantAck: kgo.AckRenew},
		{outcome: nil, wantAck: kgo.AckAccept},
		{outcome: event.ErrUnprocessable, wantAck: kgo.AckReject},
	}
	broker := fakeBroker(t)
	acks := watchAcks(broker)
	publish(t, broker, validPayload(t))
	publish(t, broker, validPayload(t))

	outcomes := make(chan error, 1)
	defer close(outcomes)
	startConsumer(t, broker, func(context.Context, event.Event) error { return <-outcomes })

	for i, step := range steps {
		t.Logf("step %d: waiting for %v", i, step.wantAck)
		outcomes <- step.outcome
		if got := receive(t, acks, deliveryTimeout); got != step.wantAck {
			t.Fatalf("ack %d after outcome %v = %v, want %v", i, step.outcome, got, step.wantAck)
		}
	}
}

// TestConsumer_RejectsUndecodablePayload pins that a poison record is rejected without reaching the handler.
func TestConsumer_RejectsUndecodablePayload(t *testing.T) {
	t.Parallel()
	broker := fakeBroker(t)
	acks := watchAcks(broker)
	publish(t, broker, []byte("{"))
	startConsumer(t, broker, func(context.Context, event.Event) error {
		t.Error("handler called")
		return nil
	})
	if got := receive(t, acks, deliveryTimeout); got != kgo.AckReject {
		t.Errorf("ack = %v, want %v", got, kgo.AckReject)
	}
}

// TestConsumer_StopsOnHungBroker pins that shutdown stays bounded while a renewal is still unanswered.
func TestConsumer_StopsOnHungBroker(t *testing.T) {
	t.Parallel()
	broker := fakeBroker(t)
	publish(t, broker, validPayload(t))
	hung := make(chan struct{})
	reportHung := sync.OnceFunc(func() { close(hung) })
	broker.ControlKey(int16(kmsg.ShareAcknowledge), func(req kmsg.Request) (kmsg.Response, error, bool) {
		reportHung()
		<-t.Context().Done()
		return req.ResponseKind(), nil, false
	})

	stop, done := startConsumer(t, broker, func(context.Context, event.Event) error {
		return errors.New("database down")
	})
	receive(t, hung, deliveryTimeout)
	stop()
	receive(t, done, stopGracePeriod)
}

// startConsumer runs a Consumer until stop is called or the test ends.
func startConsumer(
	t *testing.T, broker *kfake.Cluster, handler Handler,
) (stop context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	dropDeadLetterConfig(broker)
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		NewConsumer(broker.ListenAddrs(), "test", handler, log).Run(ctx)
	}()
	t.Cleanup(func() { <-stopped })
	return cancel, stopped
}

// receive fails the test if nothing arrives in time.
func receive[T any](t *testing.T, ch <-chan T, timeout time.Duration) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(timeout):
		t.Fatalf("nothing received within %v", timeout)
		panic("unreachable")
	}
}

// dropDeadLetterConfig strips the settings the fake broker rejects.
func dropDeadLetterConfig(broker *kfake.Cluster) {
	broker.ControlKey(int16(kmsg.IncrementalAlterConfigs),
		func(req kmsg.Request) (kmsg.Response, error, bool) {
			if alter, ok := req.(*kmsg.IncrementalAlterConfigsRequest); ok {
				for i, resource := range alter.Resources {
					alter.Resources[i].Configs = slices.DeleteFunc(resource.Configs,
						func(c kmsg.IncrementalAlterConfigsRequestResourceConfig) bool {
							return strings.HasPrefix(c.Name, "errors.deadletterqueue.")
						})
				}
			}
			return req.ResponseKind(), nil, false
		})
}

// watchAcks reports each ack, sent on its own or along with the next fetch.
func watchAcks(broker *kfake.Cluster) <-chan kgo.AckStatus {
	acks := make(chan kgo.AckStatus)
	report := func(statuses []int8) {
		for _, status := range statuses {
			acks <- kgo.AckStatus(status)
		}
	}
	broker.Control(func(req kmsg.Request) (kmsg.Response, error, bool) {
		switch r := req.(type) {
		case *kmsg.ShareAcknowledgeRequest:
			for _, topic := range r.Topics {
				for _, partition := range topic.Partitions {
					for _, batch := range partition.AcknowledgementBatches {
						report(batch.AcknowledgeTypes)
					}
				}
			}
		case *kmsg.ShareFetchRequest:
			for _, topic := range r.Topics {
				for _, partition := range topic.Partitions {
					for _, batch := range partition.AcknowledgementBatches {
						report(batch.AcknowledgeTypes)
					}
				}
			}
		}
		return req.ResponseKind(), nil, false
	})
	return acks
}

// validPayload is an event the consumer passes to its handler.
func validPayload(t *testing.T) []byte {
	t.Helper()
	product := domain.Product{ID: domain.ProductID(uuid.NewV7()), Version: 1}
	payload, err := json.Marshal(event.New(event.TypeCreated, product))
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return payload
}

// publish writes one record to the product topic.
func publish(t *testing.T, broker *kfake.Cluster, payload []byte) {
	t.Helper()
	pub := fakePublisher(t, broker)
	rec := event.Record{MessageID: uuid.NewV7(), Type: event.TypeCreated, Payload: payload}
	if err := connectAndPublish(t.Context(), pub, rec, slack); err != nil {
		t.Fatalf("publish: %v", err)
	}
}
