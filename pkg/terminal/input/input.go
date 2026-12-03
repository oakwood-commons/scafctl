// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package input provides interactive user input functionality for the terminal.
package input

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"golang.org/x/term"
)

type Input struct {
	ioStreams         *terminal.IOStreams
	cliParams         *settings.Run
	ctx               context.Context
	testMode          bool
	testResponses     []string
	testIndex         int
	interactiveReader func(ctx context.Context, in io.Reader, echo io.Writer) (string, error)
}

func New(ioStreams *terminal.IOStreams, cliParams *settings.Run) *Input {
	return &Input{
		ioStreams: ioStreams,
		cliParams: cliParams,
		testMode:  false,
	}
}

// WithContext binds ctx to i so interactive confirmation, line, and password
// prompts abort cleanly and restore terminal state when ctx is canceled.
func (i *Input) WithContext(ctx context.Context) *Input {
	if i == nil {
		return nil
	}
	i.ctx = ctx
	return i
}

func (i *Input) effectiveCtx() context.Context {
	if i != nil && i.ctx != nil {
		return i.ctx
	}
	return context.Background()
}

// NewWithTestResponses creates an Input backed by ioStreams that returns
// canned responses without requiring a real PTY on stdin, allowing callers to
// verify prompt routing (for example stderr vs stdout) in tests.
func NewWithTestResponses(ioStreams *terminal.IOStreams, cliParams *settings.Run, responses ...string) *Input {
	if cliParams == nil {
		cliParams = settings.NewCliParams()
	}
	return &Input{
		ioStreams:     ioStreams,
		cliParams:     cliParams,
		testMode:      true,
		testResponses: responses,
	}
}

func (i *Input) Confirm(opts *ConfirmOptions) (bool, error) {
	if opts == nil {
		opts = NewConfirmOptions()
	}
	if opts.SkipCondition {
		return opts.Default, nil
	}
	if !i.testMode && i.interactiveReader == nil && !i.isTTY() {
		return false, fmt.Errorf("cannot prompt for confirmation: stdin is not a terminal (pass --yes (-y) to confirm)")
	}
	promptSuffix := " (y/N): "
	if opts.Default {
		promptSuffix = " (Y/n): "
	}
	fullPrompt := opts.Prompt + promptSuffix
	fmt.Fprint(i.ioStreams.ErrOut, fullPrompt)
	response, err := i.readLine()
	if err != nil {
		return opts.Default, fmt.Errorf("failed to read confirmation: %w", err)
	}
	response = strings.TrimSpace(strings.ToLower(response))
	if response == "" {
		return opts.Default, nil
	}
	switch response {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return opts.Default, nil
	}
}

func (i *Input) ReadPassword(opts *PasswordOptions) (string, error) {
	if opts == nil {
		opts = NewPasswordOptions()
	}
	if !i.testMode && i.interactiveReader == nil && !i.isTTY() {
		return "", fmt.Errorf("cannot read password: stdin is not a terminal")
	}
	fmt.Fprint(i.ioStreams.ErrOut, opts.Prompt)
	password, err := i.readPassword()
	if err != nil {
		return "", fmt.Errorf("failed to read password: %w", err)
	}
	fmt.Fprintln(i.ioStreams.ErrOut)
	if err := i.validatePassword(password, opts); err != nil {
		return "", err
	}
	if opts.RequireConfirmation {
		fmt.Fprint(i.ioStreams.ErrOut, opts.ConfirmPrompt)
		confirmPassword, err := i.readPassword()
		if err != nil {
			return "", fmt.Errorf("failed to read confirmation password: %w", err)
		}
		fmt.Fprintln(i.ioStreams.ErrOut)
		if password != confirmPassword {
			return "", fmt.Errorf("passwords do not match")
		}
	}
	return password, nil
}

func (i *Input) ReadLine(opts *LineOptions) (string, error) {
	if opts == nil {
		opts = NewLineOptions()
	}
	if !i.testMode && i.interactiveReader == nil && !i.isTTY() {
		return "", fmt.Errorf("cannot read input: stdin is not a terminal")
	}
	fullPrompt := opts.Prompt
	if opts.Default != "" {
		fullPrompt = fmt.Sprintf("%s [%s]: ", strings.TrimSuffix(opts.Prompt, ": "), opts.Default)
	}
	fmt.Fprint(i.ioStreams.ErrOut, fullPrompt)
	line, err := i.readLine()
	if err != nil {
		return "", fmt.Errorf("failed to read input: %w", err)
	}
	line = strings.TrimSpace(line)
	if line == "" {
		if opts.Default != "" {
			line = opts.Default
		} else if !opts.AllowEmpty {
			return "", fmt.Errorf("input cannot be empty")
		}
	}
	if opts.Validator != nil {
		if err := opts.Validator(line); err != nil {
			return "", err
		}
	}
	return line, nil
}

func (i *Input) isTTY() bool {
	if f, ok := i.ioStreams.In.(*os.File); ok {
		return term.IsTerminal(int(f.Fd())) //nolint:gosec // G115: Fd() fits in int on all supported platforms
	}
	return false
}

func (i *Input) readLine() (string, error) {
	ctx := i.effectiveCtx()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if i.testMode {
		if i.testIndex >= len(i.testResponses) {
			return "", fmt.Errorf("no more test responses available")
		}
		response := i.testResponses[i.testIndex]
		i.testIndex++
		return response, nil
	}
	if i.interactiveReader != nil || (InteractiveLineSupported() && i.isTTY()) {
		reader := i.interactiveReader
		if reader == nil {
			reader = ReadInteractiveLine
		}
		line, err := reader(ctx, i.ioStreams.In, i.ioStreams.ErrOut)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(i.ioStreams.ErrOut)
				return "", ctx.Err()
			}
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if ctx.Done() == nil {
		reader := bufio.NewReader(i.ioStreams.In)
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	type readResult struct {
		line string
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		reader := bufio.NewReader(i.ioStreams.In)
		line, err := reader.ReadString('\n')
		ch <- readResult{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(i.ioStreams.ErrOut)
		return "", ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return "", res.err
		}
		return strings.TrimRight(res.line, "\r\n"), nil
	}
}

func (i *Input) readPassword() (string, error) {
	ctx := i.effectiveCtx()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if i.testMode {
		if i.testIndex >= len(i.testResponses) {
			return "", fmt.Errorf("no more test responses available")
		}
		response := i.testResponses[i.testIndex]
		i.testIndex++
		return response, nil
	}
	if i.interactiveReader != nil {
		pw, err := i.interactiveReader(ctx, i.ioStreams.In, io.Discard)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(i.ioStreams.ErrOut)
				return "", ctx.Err()
			}
			return "", err
		}
		return strings.TrimRight(pw, "\r\n"), nil
	}
	f, ok := i.ioStreams.In.(*os.File)
	if !ok {
		return "", fmt.Errorf("stdin is not a file")
	}
	if InteractiveLineSupported() && i.isTTY() {
		pw, err := ReadInteractiveLine(ctx, f, io.Discard)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(i.ioStreams.ErrOut)
				return "", ctx.Err()
			}
			return "", err
		}
		return strings.TrimRight(pw, "\r\n"), nil
	}
	fd := int(f.Fd()) //nolint:gosec // G115: Fd() fits in int on all supported platforms
	if ctx.Done() == nil {
		passwordBytes, err := term.ReadPassword(fd)
		if err != nil {
			return "", err
		}
		return string(passwordBytes), nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	oldState, stateErr := term.GetState(fd)
	type pwResult struct {
		pw  []byte
		err error
	}
	started := make(chan struct{})
	ch := make(chan pwResult, 1)
	go func() {
		close(started)
		pw, err := term.ReadPassword(fd)
		ch <- pwResult{pw: pw, err: err}
	}()
	<-started
	select {
	case <-ctx.Done():
		if cancelFileRead(f) {
			<-ch
		}
		if stateErr == nil && oldState != nil {
			_ = term.Restore(fd, oldState)
		}
		fmt.Fprintln(i.ioStreams.ErrOut)
		return "", ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return "", res.err
		}
		return string(res.pw), nil
	}
}

func (i *Input) validatePassword(password string, opts *PasswordOptions) error {
	if password == "" && !opts.AllowEmpty {
		return fmt.Errorf("password cannot be empty")
	}
	if opts.MinLength > 0 && len(password) < opts.MinLength {
		return fmt.Errorf("password must be at least %d characters", opts.MinLength)
	}
	return nil
}
