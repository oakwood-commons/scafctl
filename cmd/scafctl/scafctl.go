// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

var (
	Commit       string
	BuildVersion string
	BuildTime    string
)

func main() {
	settings.VersionInformation = settings.VersionInfo{
		Commit:       Commit,
		BuildVersion: BuildVersion,
		BuildTime:    BuildTime,
	}

	if code := scafctl.Execute(context.Background(), nil); code != exitcode.Success {
		os.Exit(code)
	}
}
