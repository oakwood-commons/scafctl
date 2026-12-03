// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugintestutil

// Actions and kinds that exercise how the host copes with a plugin that fails
// in the middle of a call. They extend the set in contract.go; see the Action
// constants there for how an action is selected.
const (
	// ActionCrashOnce terminates the whole process, as ActionCrash does, the
	// first time anything in the sandbox asks for it, and echoes on every later
	// request. The decision is recorded on disk, so it survives the plugin being
	// restarted: the first process asked crashes, its replacement does not. A
	// test of "retry after a crash" uses it with the same input on both
	// attempts. The optional "token" input names an independent one-shot, so a
	// test can arrange several.
	ActionCrashOnce = "crash-once"

	// ActionHangOnce blocks forever and ignores cancellation, as ActionHang
	// does, the first time anything in the sandbox asks for it, and echoes on
	// every later request. It takes the optional "token" input like
	// ActionCrashOnce.
	ActionHangOnce = "hang-once"

	// ActionStreamError streams one stdout chunk and then a result that carries
	// the "message" input as its error and "exitCode". Streaming only;
	// ExecuteProvider treats it as ActionError.
	ActionStreamError = "stream-error"

	// ActionStreamHang streams one stdout chunk and then blocks forever,
	// ignoring cancellation. Streaming only; ExecuteProvider treats it as
	// ActionHang.
	ActionStreamHang = "stream-hang"
)

// MalformedNull returns the JSON literal null as the response body. It is not
// malformed to the host: null decodes to an empty successful output, exactly as
// an empty body does.
const MalformedNull = "null"

// OnceTokenInput is the input key that names an independent one-shot for
// ActionCrashOnce and ActionHangOnce.
const OnceTokenInput = "token"
