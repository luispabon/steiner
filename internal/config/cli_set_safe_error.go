package config

// cliSetSafeMessage is error text that carries only source-authored words: a
// fixed label, field path, or category, with no resolved config value, map key,
// or quoted parser input. A string literal converts to it implicitly; a runtime
// string needs an explicit conversion, so marking a message as reportable under
// --set is a deliberate act.
type cliSetSafeMessage string

// cliSetSafeError marks an error whose text cliSetFinalError may report while
// --set assignments are in effect. Without the mark a late load failure is
// reported generically, because combined validation can quote any config value.
type cliSetSafeError struct {
	msg cliSetSafeMessage
}

// Error returns the marked message unchanged, so diagnostics without --set keep
// their existing text.
func (e *cliSetSafeError) Error() string {
	return string(e.msg)
}

// newCLISetSafeError marks msg as safe to report under --set.
func newCLISetSafeError(msg cliSetSafeMessage) error {
	return &cliSetSafeError{msg: msg}
}
