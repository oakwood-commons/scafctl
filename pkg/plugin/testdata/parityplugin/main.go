// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Command parityplugin serves the reference built-in providers as an external
// plugin process, through the SDK's own Serve, exactly as a plugin binary does.
// The parity tests build it and compare what it returns with what the same
// providers return in process. It is used only by those tests.
package main

import (
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl/pkg/plugin/internal/providerplugin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
)

func main() {
	sdkplugin.Serve(providerplugin.New(
		staticprovider.New(),
		gotmplprovider.NewGoTemplateProvider(),
		fileprovider.NewFileProvider(),
		messageprovider.NewMessageProvider(),
		celprovider.NewCelProvider(),
	))
}
