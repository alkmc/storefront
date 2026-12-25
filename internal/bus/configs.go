package bus

import (
	"context"
	"fmt"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

// setConfigs sends a raw request, as kadm does not cover groups and returns no error for a refused topic.
func setConfigs(
	ctx context.Context,
	client *kgo.Client,
	kind kmsg.ConfigResourceType,
	name string,
	configs map[string]string,
) error {
	req := kmsg.NewPtrIncrementalAlterConfigsRequest()
	req.Resources = append(req.Resources, configResource(kind, name, configs))

	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return fmt.Errorf("configure %s: %w", name, err)
	}
	for _, r := range resp.Resources {
		if err := kerr.ErrorForCode(r.ErrorCode); err != nil {
			return fmt.Errorf("configure %s: %w", name, err)
		}
	}
	return nil
}

func configResource(
	kind kmsg.ConfigResourceType, name string, configs map[string]string,
) kmsg.IncrementalAlterConfigsRequestResource {
	resource := kmsg.NewIncrementalAlterConfigsRequestResource()
	resource.ResourceType = kind
	resource.ResourceName = name
	for key, value := range configs {
		config := kmsg.NewIncrementalAlterConfigsRequestResourceConfig()
		config.Name = key
		config.Value = new(value)
		resource.Configs = append(resource.Configs, config)
	}
	return resource
}
