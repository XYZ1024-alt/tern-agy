package acp

// SetAfterPromptHistoryReadHookForTest registers a callback run immediately
// after `PrependPromptHistory` or `AppendPromptHistory` reads the current
// history file while holding the state lock, returning a restore function.
func SetAfterPromptHistoryReadHookForTest(hook func()) func() {
	prev := testAfterHistoryReadHook
	testAfterHistoryReadHook = hook
	return func() {
		testAfterHistoryReadHook = prev
	}
}
