package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	// Topic carries product events.
	Topic = "storefront.product"

	headerMessageID = "message-id"
	headerEventType = "event-type"

	// brokerDefault leaves the partition count and replication factor to the broker's settings.
	brokerDefault = -1
)

// ensureTopic creates the product topic unless it already exists.
func ensureTopic(ctx context.Context, client *kgo.Client) error {
	_, err := kadm.NewClient(client).CreateTopic(ctx, brokerDefault, brokerDefault, nil, Topic)
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", Topic, err)
	}
	return nil
}
