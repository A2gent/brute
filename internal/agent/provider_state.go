package agent

func WithoutProviderState(metadata map[string]interface{}) map[string]interface{} {
	clean := make(map[string]interface{}, len(metadata))
	for key, value := range metadata {
		switch key {
		case messageMetadataProviderSessionCursor, messageMetadataProviderSessionIdentity, messageMetadataResponseID, messageMetadataReasoningItems, "reasoning_context_epoch":
			continue
		}
		clean[key] = value
	}
	return clean
}
