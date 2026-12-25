package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const (
	// Topic carries product events.
	Topic = "storefront.product"

	headerMessageID = "message-id"
	headerEventType = "event-type"

	// brokerDefault leaves the partition count and replication factor to the broker's settings.
	brokerDefault = -1
)

// Names of the Kafka settings this package changes.
const (
	retention           = "retention.ms"
	acceptDeadLetters   = "errors.deadletterqueue.group.enable"
	deadLetterTopicName = "errors.deadletterqueue.topic.name"
	copyDeadLetters     = "errors.deadletterqueue.copy.record.enable"
	offsetReset         = "share.auto.offset.reset"
	deliveryLimit       = "share.delivery.count.limit"
)

// ensureTopic creates a missing topic and leaves an existing one as it is.
func ensureTopic(ctx context.Context, client *kgo.Client, topic string) error {
	admin := kadm.NewClient(client)
	_, err := admin.CreateTopic(ctx, brokerDefault, brokerDefault, nil, topic)
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	return nil
}

// ensureDeadLetterTopic lets share groups write to the topic and keeps its records forever.
func ensureDeadLetterTopic(ctx context.Context, client *kgo.Client, topic string) error {
	if err := ensureTopic(ctx, client, topic); err != nil {
		return err
	}
	return setConfigs(ctx, client, kmsg.ConfigResourceTypeTopic, topic, map[string]string{
		acceptDeadLetters: "true",
		retention:         "-1",
	})
}

// configureGroup makes a new group read from the oldest event and keep the ones it rejects.
func configureGroup(ctx context.Context, client *kgo.Client, group, deadLetterTopic string) error {
	return setConfigs(ctx, client, kmsg.ConfigResourceTypeGroupConfig, group, map[string]string{
		offsetReset:         "earliest",
		deliveryLimit:       "10",
		deadLetterTopicName: deadLetterTopic,
		copyDeadLetters:     "true",
	})
}
