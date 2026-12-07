package agent

import "slices"

func cloneSnapshotMessages(messages []Message) []Message {
	if len(messages) == 0 {
		return nil
	}
	out := slices.Clone(messages)
	for i := range out {
		if messages[i].PendingImageDelivery() == nil {
			continue
		}
		metadata := *messages[i].ProviderMetadata
		metadata.PendingImageDelivery = clonePendingImageDelivery(metadata.PendingImageDelivery)
		out[i].ProviderMetadata = &metadata
	}
	return out
}

func cloneMessageWithImageDelivery(message Message) Message {
	if message.PendingImageDelivery() == nil {
		return message
	}
	metadata := *message.ProviderMetadata
	metadata.PendingImageDelivery = clonePendingImageDelivery(metadata.PendingImageDelivery)
	message.ProviderMetadata = &metadata
	return message
}
