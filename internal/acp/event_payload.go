package acp

// eventPayload decodes an output event payload that is a value or a non-nil
// pointer to the expected event type.
func eventPayload[T any](payload any) (T, bool) {
	if v, ok := payload.(T); ok {
		return v, true
	}
	if v, ok := payload.(*T); ok && v != nil {
		return *v, true
	}
	var zero T
	return zero, false
}
