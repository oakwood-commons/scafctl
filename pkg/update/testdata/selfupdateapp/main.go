// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Command selfupdateapp is a minimal standalone CLI binary compiled by
// pkg/update/live_selfupdate_test.go to exercise real running-process
// self-overwrite, smoke-checking, stale .old.exe cleanup, and rollback across
// Linux, macOS, and Windows.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

var appVersion = "0.0.0-dev"

func main() {
	update.CleanupStaleOldExecutable(os.Args)

	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: selfupdateapp <version|update|rollback>")
		os.Exit(2)
	}

	switch os.Args[1] {
	case "version":
		out, err := json.Marshal(map[string]any{
			"version":      appVersion,
			"buildVersion": appVersion,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = os.Stdout.Write(append(out, '\n'))
	case "update", "rollback":
		if err := runSelfUpdateAction(os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func runSelfUpdateAction(verb string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	ctx = config.WithConfig(ctx, &config.Config{
		HTTPClient: config.HTTPClientConfig{
			AllowedPrivateCIDRs: config.PrivateCIDRList("127.0.0.0/8", "::1/128"),
		},
	})

	apiURL := os.Getenv("TEST_GITHUB_API_URL")
	pubKeyPEM := os.Getenv("TEST_SIGSTORE_PUBKEY_PEM")

	backend := update.NewGitHubBackend(
		update.GitHubConfig{
			Owner:                "oakwood-commons",
			Repo:                 "selfupdateapp",
			ProjectName:          "selfupdateapp",
			APIBaseURL:           apiURL,
			DisableGHCLIFallback: true,
		},
		"selfupdateapp",
	)

	var sigCfg *update.SigstoreConfig
	if pubKeyPEM != "" {
		sigCfg = &update.SigstoreConfig{
			PublicKeyPEM: []byte(pubKeyPEM),
			IgnoreTlog:   true,
		}
	}

	updater, err := update.NewUpdater(&update.Config{
		BinaryName:     "selfupdateapp",
		CurrentVersion: appVersion,
		MaxBackups:     2,
		Backend:        backend,
		Sigstore:       sigCfg,
	})
	if err != nil {
		return err
	}

	if verb == "rollback" {
		res, rbErr := updater.Rollback(ctx, update.RollbackOptions{SkipConfirm: true})
		if rbErr != nil {
			return rbErr
		}
		return json.NewEncoder(os.Stdout).Encode(res)
	}

	res, upErr := updater.Update(ctx, update.RunOptions{SkipConfirm: true})
	if upErr != nil {
		return upErr
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}
