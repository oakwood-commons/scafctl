// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
)

// defaultOnceToken names the one-shot used when the input gives no token.
const defaultOnceToken = "default"

// oncePattern restricts tokens to what is safe in a file name.
var oncePattern = regexp.MustCompile(`[^a-z0-9-]+`)

// misbehave ends or wedges the process when the JSON input selects the crash,
// panic or hang action, as ExecuteProvider does, and returns for any other
// input. It lets the RPCs that have no action of their own (what-if and
// dependency extraction) fail in the middle of a call too.
func misbehave(raw []byte) {
	in, err := decodeInput(raw)
	if err != nil {
		return
	}
	switch actionOf(in) {
	case plugintestutil.ActionCrash:
		crash(in)
	case plugintestutil.ActionPanic:
		panic(inducedPanic)
	case plugintestutil.ActionHang:
		select {}
	}
}

// firstTime reports whether this is the first request in the sandbox to ask for
// the one-shot behavior named by action and the input's token. The answer is
// kept on disk, in the sandbox, so it is shared by every plugin process the
// host starts there: the first process asked misbehaves and a restarted one
// does not.
func firstTime(action string, in map[string]any) bool {
	token := oncePattern.ReplaceAllString(str(in, plugintestutil.OnceTokenInput), "")
	if token == "" {
		token = defaultOnceToken
	}
	marker := filepath.Join(stateDir(), "once-"+action+"-"+token)
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, stateFileMode) //nolint:gosec // marker is under the sandbox, the token is sanitized
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// streamError sends one stdout chunk and then a result carrying an error, as a
// provider that fails part-way through its work does.
func (f *fixture) streamError(stream proto.PluginService_ExecuteProviderStreamServer, in map[string]any) error {
	first := &proto.ExecuteProviderStreamChunk{
		Chunk: &proto.ExecuteProviderStreamChunk_Stdout{Stdout: []byte("partial\n")},
	}
	if err := f.send(stream, first); err != nil {
		return err
	}
	result := &proto.ExecuteProviderResponse{
		Error:    str(in, "message"),
		ExitCode: int32(num(in, "exitCode", 0)), //nolint:gosec // test input, small values
	}
	if result.Error == "" {
		result.Error = fmt.Sprintf("%s failed", plugintestutil.ActionStreamError)
	}
	return f.send(stream, &proto.ExecuteProviderStreamChunk{
		Chunk: &proto.ExecuteProviderStreamChunk_Result{Result: result},
	})
}

// streamHang sends one stdout chunk and then blocks forever, as a provider that
// wedges part-way through its work does. It ignores cancellation.
func (f *fixture) streamHang(stream proto.PluginService_ExecuteProviderStreamServer) error {
	first := &proto.ExecuteProviderStreamChunk{
		Chunk: &proto.ExecuteProviderStreamChunk_Stdout{Stdout: []byte("partial\n")},
	}
	if err := f.send(stream, first); err != nil {
		return err
	}
	select {}
}
