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

// TestConsumer_SettlesBatch pins the acks sent for the whole batch after each handler outcome.
func TestConsumer_SettlesBatch(t *testing.T) {
	t.Parallel()
	errDown := errors.New("database down")
	steps := []struct {
		outcome  error
		wantAcks []kgo.AckStatus
	}{
		{outcome: errDown, wantAcks: []kgo.AckStatus{kgo.AckRenew, kgo.AckRenew}},
		{outcome: nil, wantAcks: []kgo.AckStatus{kgo.AckAccept, kgo.AckAccept}},
	}
	broker := fakeBroker(t)
	acks := watchAcks(broker)
	publish(t, broker, validPayload(t), validPayload(t))

	outcomes := make(chan error, 1)
	defer close(outcomes)
	startConsumer(t, broker, func(context.Context, []event.Event) error { return <-outcomes })

	for _, step := range steps {
		outcomes <- step.outcome
		if got := receiveAcks(t, acks, len(step.wantAcks)); !slices.Equal(got, step.wantAcks) {
			t.Fatalf("acks after outcome %v = %v, want %v", step.outcome, got, step.wantAcks)
		}
	}
}

// TestConsumer_RejectsOnlyThePoison pins that one unprocessable event does not take its batch with it.
func TestConsumer_RejectsOnlyThePoison(t *testing.T) {
	t.Parallel()
	broker := fakeBroker(t)
	acks := watchAcks(broker)
	poison := event.New(event.TypeCreated, domain.Product{ID: domain.ProductID(uuid.NewV7()), Version: 1})
	publish(t, broker, validPayload(t), marshal(t, poison), validPayload(t), validPayload(t))
	startConsumer(t, broker, func(_ context.Context, events []event.Event) error {
		if slices.ContainsFunc(events, func(e event.Event) bool { return e.EventID == poison.EventID }) {
			return event.ErrUnprocessable
		}
		return nil
	})
	want := []kgo.AckStatus{kgo.AckAccept, kgo.AckReject, kgo.AckAccept, kgo.AckAccept}
	if got := receiveAcks(t, acks, len(want)); !slices.Equal(got, want) {
		t.Errorf("acks = %v, want %v", got, want)
	}
}

// TestConsumer_RejectsUndecodablePayload pins that a poison record is rejected without reaching the handler.
func TestConsumer_RejectsUndecodablePayload(t *testing.T) {
	t.Parallel()
	broker := fakeBroker(t)
	acks := watchAcks(broker)
	publish(t, broker, []byte("{"))
	startConsumer(t, broker, func(context.Context, []event.Event) error {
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

	stop, done := startConsumer(t, broker, func(context.Context, []event.Event) error {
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

// receiveAcks collects the next n acks.
func receiveAcks(t *testing.T, acks <-chan kgo.AckStatus, n int) []kgo.AckStatus {
	t.Helper()
	got := make([]kgo.AckStatus, n)
	for i := range got {
		got[i] = receive(t, acks, deliveryTimeout)
	}
	return got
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

// watchAcks reports each record's ack in offset order, sent on its own or along with the next fetch.
func watchAcks(broker *kfake.Cluster) <-chan kgo.AckStatus {
	acks := make(chan kgo.AckStatus)
	report := func(first, last int64, statuses []int8) {
		for i := range int(last - first + 1) {
			acks <- kgo.AckStatus(statuses[min(i, len(statuses)-1)])
		}
	}
	broker.Control(func(req kmsg.Request) (kmsg.Response, error, bool) {
		switch r := req.(type) {
		case *kmsg.ShareAcknowledgeRequest:
			for _, topic := range r.Topics {
				for _, partition := range topic.Partitions {
					for _, batch := range partition.AcknowledgementBatches {
						report(batch.FirstOffset, batch.LastOffset, batch.AcknowledgeTypes)
					}
				}
			}
		case *kmsg.ShareFetchRequest:
			for _, topic := range r.Topics {
				for _, partition := range topic.Partitions {
					for _, batch := range partition.AcknowledgementBatches {
						report(batch.FirstOffset, batch.LastOffset, batch.AcknowledgeTypes)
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
	return marshal(t, event.New(event.TypeCreated, product))
}

func marshal(t *testing.T, e event.Event) []byte {
	t.Helper()
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return payload
}

// publish writes the payloads to the product topic as one batch.
func publish(t *testing.T, broker *kfake.Cluster, payloads ...[]byte) {
	t.Helper()
	pub := fakePublisher(t, broker)
	if err := pub.Connect(t.Context()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	records := make([]event.Record, len(payloads))
	for i, payload := range payloads {
		records[i] = event.Record{MessageID: uuid.NewV7(), Type: event.TypeCreated, Payload: payload}
	}
	if err := errors.Join(pub.Publish(t.Context(), records)...); err != nil {
		t.Fatalf("publish: %v", err)
	}
}
