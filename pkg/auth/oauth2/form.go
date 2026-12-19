// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package oauth2

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// AddFormSchema returns the JSON Schema with x-kvx-form extensions covering
// all handler configuration flags of 'auth oauth2 add -i'.
func AddFormSchema(binaryName string) ([]byte, error) {
	if strings.TrimSpace(binaryName) == "" {
		binaryName = settings.CliBinaryName
	}

	fieldOrder := []string{
		"name",
		"display-name",
		"default-flow",
		"client-id",
		"authorize-url",
		"token-url",
		"device-auth-url",
		"scopes",
		"client-secret",
		"federated-token",
		"federated-token-file",
		"audience",
		"workload-identity-grant-type",
		"subject-token-type",
		"token",
		"username",
		"callback-port",
		"callback-path",
		"callback-host",
		"device-code-poll-interval",
		"disable-pkce",
		"disable-state",
		"response-type",
		"verify-url",
		"registry",
		"registry-username",
		"git-host",
		"git-username",
		"force",
	}

	doc := map[string]any{
		"$schema":  "https://json-schema.org/draft/2020-12/schema",
		"type":     "object",
		"required": []string{"name"},
		"x-kvx-form": map[string]any{
			"title":         "Add Custom OAuth2 Handler",
			"description":   "Configure a custom OAuth2 handler in config.yaml. Press Alt+D to preview, Ctrl+S to save.",
			"target":        "auth-oauth2-add",
			"commandPrefix": binaryName + " auth oauth2 add",
			"argStyle":      tui.FormArgStyleFlags,
			"fieldOrder":    fieldOrder,
		},
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"title":       "Handler Name",
				"description": "Unique lowercase handler identifier (e.g. my-idp)",
				"minLength":   1,
				"maxLength":   64,
			},
			"display-name": map[string]any{
				"type":        "string",
				"title":       "Display Name",
				"description": "Human-readable display name",
				"maxLength":   128,
			},
			"default-flow": map[string]any{
				"type":        "string",
				"title":       "Default Flow",
				"description": "Default OAuth2 authentication flow",
				"default":     "interactive",
				"enum":        []string{"interactive", "device_code", "client_credentials", "workload_identity", "pat"},
			},
			"client-id": map[string]any{
				"type":        "string",
				"title":       "Client ID",
				"description": "OAuth2 client identifier",
				"maxLength":   256,
			},
			"authorize-url": map[string]any{
				"type":        "string",
				"title":       "Authorize URL",
				"description": "OAuth2 authorization endpoint URL (interactive flow)",
				"maxLength":   2048,
			},
			"token-url": map[string]any{
				"type":        "string",
				"title":       "Token URL",
				"description": "OAuth2 token endpoint URL",
				"maxLength":   2048,
			},
			"device-auth-url": map[string]any{
				"type":        "string",
				"title":       "Device Auth URL",
				"description": "OAuth2 device authorization endpoint URL (device_code flow)",
				"maxLength":   2048,
			},
			"scopes": map[string]any{
				"type":        "string",
				"title":       "Scopes",
				"description": "Comma-separated default OAuth2 scopes (e.g. openid,profile,email)",
				"maxLength":   1024,
			},
			"client-secret": map[string]any{
				"type":        "string",
				"title":       "Client Secret Ref",
				"description": "SecretRef URI (secret://<name>, env://<VAR>, or file://<path>); bare secrets are rejected",
				"format":      "password",
				"writeOnly":   true,
				"maxLength":   512,
			},
			"federated-token": map[string]any{
				"type":        "string",
				"title":       "Federated Token Ref",
				"description": "Workload identity JWT SecretRef URI (secret://, env://, or file://)",
				"format":      "password",
				"writeOnly":   true,
				"maxLength":   512,
			},
			"federated-token-file": map[string]any{
				"type":        "string",
				"title":       "Federated Token File",
				"description": "Path to projected workload identity JWT file",
				"maxLength":   1024,
			},
			"audience": map[string]any{
				"type":        "string",
				"title":       "Audience",
				"description": "Target audience for workload identity token exchange",
				"maxLength":   512,
			},
			"workload-identity-grant-type": map[string]any{
				"type":        "string",
				"title":       "Workload Identity Grant Type",
				"description": "Workload identity grant mode (leave empty unless using workload_identity)",
				"default":     "",
				"enum":        []string{"", "client_credentials", "token_exchange"},
			},
			"subject-token-type": map[string]any{
				"type":        "string",
				"title":       "Subject Token Type",
				"description": "RFC 8693 subject_token_type URI for token_exchange mode",
				"maxLength":   512,
			},
			"token": map[string]any{
				"type":        "string",
				"title":       "Static Token Ref",
				"description": "Static/robot bearer token SecretRef URI (secret://, env://, or file://)",
				"format":      "password",
				"writeOnly":   true,
				"maxLength":   512,
			},
			"username": map[string]any{
				"type":        "string",
				"title":       "Username",
				"description": "Static/robot account username (literal or SecretRef URI)",
				"maxLength":   256,
			},
			"callback-port": map[string]any{
				"type":        "integer",
				"title":       "Callback Port",
				"description": "Local callback port for interactive flow (0 = random, or 1024-65535)",
				"default":     0,
				"minimum":     0,
				"maximum":     65535,
			},
			"callback-path": map[string]any{
				"type":        "string",
				"title":       "Callback Path",
				"description": "Callback URL path for interactive flow (default: /)",
				"maxLength":   256,
			},
			"callback-host": map[string]any{
				"type":        "string",
				"title":       "Callback Host",
				"description": "Callback host for interactive flow",
				"default":     "",
				"enum":        []string{"", "localhost", "127.0.0.1", "::1"},
			},
			"device-code-poll-interval": map[string]any{
				"type":        "integer",
				"title":       "Device Code Poll Interval",
				"description": "Polling interval in seconds for device_code flow (0 = server default)",
				"default":     0,
				"minimum":     0,
				"maximum":     3600,
			},
			"disable-pkce": map[string]any{
				"type":        "boolean",
				"title":       "Disable PKCE",
				"description": "Disable PKCE for servers that reject code_challenge parameters",
				"default":     false,
			},
			"disable-state": map[string]any{
				"type":        "boolean",
				"title":       "Disable State",
				"description": "Disable OAuth2 state validation for non-compliant implicit-grant servers that omit state (only valid when responseType is token)",
				"default":     false,
			},
			"response-type": map[string]any{
				"type":        "string",
				"title":       "Response Type",
				"description": "OAuth2 authorization response type",
				"default":     "",
				"enum":        []string{"", "code", "token"},
			},
			"verify-url": map[string]any{
				"type":        "string",
				"title":       "Verify URL",
				"description": "Optional token verification endpoint URL",
				"maxLength":   2048,
			},
			"registry": map[string]any{
				"type":        "string",
				"title":       "OCI Registry",
				"description": "Optional OCI registry host for automatic credential bridging",
				"maxLength":   256,
			},
			"registry-username": map[string]any{
				"type":        "string",
				"title":       "OCI Registry Username",
				"description": "Optional OCI registry username convention",
				"maxLength":   256,
			},
			"git-host": map[string]any{
				"type":        "string",
				"title":       "Git HTTPS Host",
				"description": "Optional Git HTTPS host for automatic git-credential routing",
				"maxLength":   256,
			},
			"git-username": map[string]any{
				"type":        "string",
				"title":       "Git HTTPS Username",
				"description": "Optional Git HTTPS username convention",
				"maxLength":   256,
			},
			"force": map[string]any{
				"type":        "boolean",
				"title":       "Overwrite Existing",
				"description": "Overwrite an existing custom OAuth2 handler with the same name",
				"default":     false,
			},
		},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling auth oauth2 add form schema: %w", err)
	}
	return raw, nil
}

// InitialFormValues converts a pre-populated CustomOAuth2Config (from flags or
// --from-file) into initial kvx form values.
func InitialFormValues(entry appconfig.CustomOAuth2Config, force bool) map[string]any {
	vals := make(map[string]any)
	setStr := func(k, v string) {
		if v != "" {
			vals[k] = v
		}
	}
	setStr("name", entry.Name)
	setStr("display-name", entry.DisplayName)
	setStr("default-flow", entry.DefaultFlow)
	setStr("client-id", entry.ClientID)
	setStr("authorize-url", entry.AuthorizeURL)
	setStr("token-url", entry.TokenURL)
	setStr("device-auth-url", entry.DeviceAuthURL)
	if len(entry.Scopes) > 0 {
		vals["scopes"] = strings.Join(entry.Scopes, ",")
	}
	setStr("client-secret", entry.ClientSecret)
	setStr("federated-token", string(entry.FederatedToken))
	setStr("federated-token-file", entry.FederatedTokenFile)
	setStr("audience", entry.Audience)
	setStr("workload-identity-grant-type", entry.WorkloadIdentityGrantType)
	setStr("subject-token-type", entry.SubjectTokenType)
	setStr("token", string(entry.Token))
	setStr("username", entry.Username)
	if entry.CallbackPort != 0 {
		vals["callback-port"] = entry.CallbackPort
	}
	setStr("callback-path", entry.CallbackPath)
	setStr("callback-host", entry.CallbackHost)
	if entry.DeviceCodePollInterval != 0 {
		vals["device-code-poll-interval"] = entry.DeviceCodePollInterval
	}
	if entry.DisablePKCE {
		vals["disable-pkce"] = true
	}
	if entry.DisableState {
		vals["disable-state"] = true
	}
	setStr("response-type", entry.ResponseType)
	setStr("verify-url", entry.VerifyURL)
	setStr("registry", entry.Registry)
	setStr("registry-username", entry.RegistryUsername)
	setStr("git-host", entry.GitHost)
	setStr("git-username", entry.GitUsername)
	if force {
		vals["force"] = true
	}
	return vals
}

// ConfigFromFormValues applies submitted kvx form values onto base and returns
// the updated CustomOAuth2Config and force flag. Preserves nested file-loaded
// fields (such as tokenExchange, dynamicClientRegistration, identityFields)
// that are not directly editable in the flat form.
func ConfigFromFormValues(base appconfig.CustomOAuth2Config, values map[string]any) (appconfig.CustomOAuth2Config, bool) {
	entry := base
	var force bool
	if values == nil {
		return entry, false
	}

	strVal := func(key string) (string, bool) {
		v, exists := values[key]
		if !exists || v == nil {
			return "", false
		}
		s, ok := v.(string)
		if !ok {
			return "", false
		}
		return strings.TrimSpace(s), true
	}
	intVal := func(key string) (int, bool) {
		v, exists := values[key]
		if !exists || v == nil {
			return 0, false
		}
		switch n := v.(type) {
		case int:
			return n, true
		case int64:
			return int(n), true
		case float64:
			return int(n), true
		case json.Number:
			i, err := strconv.Atoi(n.String())
			return i, err == nil
		default:
			return 0, false
		}
	}

	if s, ok := strVal("name"); ok {
		entry.Name = s
	}
	if s, ok := strVal("display-name"); ok {
		entry.DisplayName = s
	}
	if s, ok := strVal("default-flow"); ok {
		entry.DefaultFlow = s
	}
	if s, ok := strVal("client-id"); ok {
		entry.ClientID = s
	}
	if s, ok := strVal("authorize-url"); ok {
		entry.AuthorizeURL = s
	}
	if s, ok := strVal("token-url"); ok {
		entry.TokenURL = s
	}
	if s, ok := strVal("device-auth-url"); ok {
		entry.DeviceAuthURL = s
	}
	if s, ok := strVal("scopes"); ok {
		if s == "" {
			entry.Scopes = nil
		} else {
			var scopes []string
			for _, part := range strings.Split(s, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					scopes = append(scopes, trimmed)
				}
			}
			entry.Scopes = scopes
		}
	}
	if s, ok := strVal("client-secret"); ok {
		entry.ClientSecret = s
	}
	if s, ok := strVal("federated-token"); ok {
		entry.FederatedToken = appconfig.SecretRef(s)
	}
	if s, ok := strVal("federated-token-file"); ok {
		entry.FederatedTokenFile = s
	}
	if s, ok := strVal("audience"); ok {
		entry.Audience = s
	}
	if s, ok := strVal("workload-identity-grant-type"); ok {
		entry.WorkloadIdentityGrantType = s
	}
	if s, ok := strVal("subject-token-type"); ok {
		entry.SubjectTokenType = s
	}
	if s, ok := strVal("token"); ok {
		entry.Token = appconfig.SecretRef(s)
	}
	if s, ok := strVal("username"); ok {
		entry.Username = s
	}
	if n, ok := intVal("callback-port"); ok {
		entry.CallbackPort = n
	}
	if s, ok := strVal("callback-path"); ok {
		entry.CallbackPath = s
	}
	if s, ok := strVal("callback-host"); ok {
		entry.CallbackHost = s
	}
	if n, ok := intVal("device-code-poll-interval"); ok {
		entry.DeviceCodePollInterval = n
	}
	if b, ok := values["disable-pkce"].(bool); ok {
		entry.DisablePKCE = b
	}
	if b, ok := values["disable-state"].(bool); ok {
		entry.DisableState = b
	}
	if s, ok := strVal("response-type"); ok {
		entry.ResponseType = s
	}
	if s, ok := strVal("verify-url"); ok {
		entry.VerifyURL = s
	}
	if s, ok := strVal("registry"); ok {
		entry.Registry = s
	}
	if s, ok := strVal("registry-username"); ok {
		entry.RegistryUsername = s
	}
	if s, ok := strVal("git-host"); ok {
		entry.GitHost = s
	}
	if s, ok := strVal("git-username"); ok {
		entry.GitUsername = s
	}
	if b, ok := values["force"].(bool); ok {
		force = b
	}

	return entry, force
}

// PreviewFromFormValues returns a redacted preview representation of the
// CustomOAuth2Config that would be persisted to config.yaml.
func PreviewFromFormValues(base appconfig.CustomOAuth2Config, values map[string]any) map[string]any {
	entry, force := ConfigFromFormValues(base, values)
	preview := map[string]any{
		"name":        entry.Name,
		"defaultFlow": entry.DefaultFlow,
		"force":       force,
	}
	if entry.DisplayName != "" {
		preview["displayName"] = entry.DisplayName
	}
	if entry.ClientID != "" {
		preview["clientId"] = entry.ClientID
	}
	if entry.AuthorizeURL != "" {
		preview["authorizeUrl"] = entry.AuthorizeURL
	}
	if entry.TokenURL != "" {
		preview["tokenUrl"] = entry.TokenURL
	}
	if entry.DeviceAuthURL != "" {
		preview["deviceAuthUrl"] = entry.DeviceAuthURL
	}
	if len(entry.Scopes) > 0 {
		preview["scopes"] = entry.Scopes
	}
	if entry.ClientSecret != "" {
		preview["clientSecret"] = redactPreviewSecretRef(entry.ClientSecret)
	}
	if entry.FederatedToken != "" {
		preview["federatedToken"] = redactPreviewSecretRef(string(entry.FederatedToken))
	}
	if entry.FederatedTokenFile != "" {
		preview["federatedTokenFile"] = entry.FederatedTokenFile
	}
	if entry.Token != "" {
		preview["token"] = redactPreviewSecretRef(string(entry.Token))
	}
	if entry.Registry != "" {
		preview["registry"] = entry.Registry
	}
	if entry.GitHost != "" {
		preview["gitHost"] = entry.GitHost
	}
	return preview
}

func redactPreviewSecretRef(v string) string {
	if appconfig.IsSecretRef(v) {
		return v
	}
	return tui.MaskedSecretPlaceholder
}
