// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"oras.land/oras-go/v2/registry/remote/auth"
)

const (
	// DockerAuthMechanismAuths indicates inline static credentials in the "auths" map.
	DockerAuthMechanismAuths = "auths"
	// DockerAuthMechanismCredHelper indicates a host-specific helper in "credHelpers".
	DockerAuthMechanismCredHelper = "credHelper"
	// DockerAuthMechanismCredsStore indicates a default credential store in "credsStore".
	DockerAuthMechanismCredsStore = "credsStore"
)

// DockerCredentialEntry describes non-secret metadata for a registry credential
// discovered in a Docker or Podman config file. Secret material (passwords,
// tokens, identity tokens, raw base64 auth strings) is never stored or returned.
type DockerCredentialEntry struct {
	Host       string `json:"host" yaml:"host"`
	SourcePath string `json:"sourcePath" yaml:"sourcePath"`
	Mechanism  string `json:"mechanism" yaml:"mechanism"`
	HelperName string `json:"helperName,omitempty" yaml:"helperName,omitempty"`
	Username   string `json:"username,omitempty" yaml:"username,omitempty"`
}

// FormatSource returns a concise human-readable label describing the container
// config mechanism, optional helper name, and shortened source file path
// (e.g. "docker auths (~/.docker/config.json)",
// "docker credHelper: desktop (~/.docker/config.json)",
// "docker credsStore: osxkeychain (~/.docker/config.json)").
func (e DockerCredentialEntry) FormatSource() string {
	return formatDockerConfigSource(e.Mechanism, e.HelperName, e.SourcePath)
}

// CredentialStore provides OCI registry credentials from docker config.
// It supports both static credentials and docker credential helpers,
// with a fallback to scafctl's native credential store.
type CredentialStore struct {
	configPath  string
	config      *dockerConfig
	configErr   error
	nativeStore *NativeCredentialStore
	logger      logr.Logger
}

// dockerConfig represents the structure of ~/.docker/config.json
type dockerConfig struct {
	Auths       map[string]dockerAuthEntry `json:"auths"`
	CredHelpers map[string]string          `json:"credHelpers"`
	CredsStore  string                     `json:"credsStore"`
}

// dockerAuthEntry represents a single auth entry in docker config.
type dockerAuthEntry struct {
	Auth          string `json:"auth"`
	Username      string `json:"username"`
	Password      string `json:"password"` //nolint:gosec // G117: not a hardcoded credential, stores docker auth data
	IdentityToken string `json:"identitytoken"`
}

// credHelperResponse is the response from docker credential helpers.
type credHelperResponse struct {
	Username string `json:"Username"`
	Secret   string `json:"Secret"` //nolint:gosec // G117: not a hardcoded credential, stores docker cred helper response
}

// NewCredentialStore creates a credential store from the default docker config.
// It looks for config in the following order:
// 1. $DOCKER_CONFIG/config.json
// 2. ~/.docker/config.json
// 3. $XDG_RUNTIME_DIR/containers/auth.json (podman rootless)
// 4. ~/.config/containers/auth.json (podman)
// 5. /run/containers/$UID/auth.json (podman rootless fallback)
func NewCredentialStore(logger logr.Logger) (*CredentialStore, error) {
	return newCredentialStore(logger, "", false)
}

// NewCredentialStoreReadOnly creates a credential store whose backing secrets
// store is opened strictly read-only without orphan cleanup, key generation, or
// directory creation.
func NewCredentialStoreReadOnly(logger logr.Logger, binaryName string) (*CredentialStore, error) {
	return newCredentialStore(logger, binaryName, true)
}

// NewCredentialStoreMetadataOnly creates a strictly read-only credential store
// for inspecting credential sources (Docker/Podman config and native registry
// index metadata) without opening the encrypted secrets store, touching the OS
// keyring, or executing external credential helpers.
func NewCredentialStoreMetadataOnly(logger logr.Logger, binaryName string) *CredentialStore {
	nativeStore := NewNativeCredentialStoreFor(binaryName, nil)
	store, _ := newCredentialStoreWithNativeStore(logger, nativeStore)
	return store
}

// NewCredentialStoreFromContext creates a credential store scoped to the binary
// name in ctx, reusing a usable secrets.Store from ctx (such as
// RootOptions.SecretStore) via a non-mutating read-only view before falling
// back to a read-only secrets store.
func NewCredentialStoreFromContext(ctx context.Context, logger logr.Logger) (*CredentialStore, error) {
	return newCredentialStoreFromContext(ctx, "", true, logger)
}

func newCredentialStoreFromContext(ctx context.Context, binaryName string, readOnly bool, logger logr.Logger) (*CredentialStore, error) {
	binName := resolveNativeBinaryName(ctx, binaryName)
	requireSecure := effectiveRequireSecureKeyringFromContext(ctx, binName)

	var nativeStore *NativeCredentialStore
	if ss := secrets.UsableContextStore(ctx, binName); ss != nil && secrets.SatisfiesSecureKeyring(ss, requireSecure) {
		if readOnly {
			ss = secrets.ReadOnlyView(ss)
		}
		nativeStore = NewNativeCredentialStoreFor(binName, ss)
	} else {
		secretOpts := []secrets.Option{
			secrets.WithLogger(logger),
			secrets.WithBinaryName(binName),
			secrets.WithRequireSecureKeyring(requireSecure),
			secrets.WithOrphanCleanup(false),
			secrets.WithReadOnly(true),
		}
		if opened, err := secrets.New(secretOpts...); err == nil {
			nativeStore = NewNativeCredentialStoreFor(binName, opened)
		} else {
			logger.V(1).Info("secrets store unavailable; native credentials will use plaintext metadata only", "error", err)
			nativeStore = NewNativeCredentialStoreFor(binName, nil)
		}
	}

	return newCredentialStoreWithNativeStore(logger, nativeStore)
}

func newCredentialStore(logger logr.Logger, binaryName string, readOnly bool) (*CredentialStore, error) {
	// Initialize an encrypted secrets store for the native credential store.
	// Errors are non-fatal: the native store degrades gracefully to plaintext JSON.
	var nativeStore *NativeCredentialStore
	secretOpts := []secrets.Option{secrets.WithLogger(logger)}
	if binaryName != "" {
		secretOpts = append(secretOpts, secrets.WithBinaryName(binaryName))
	}
	if readOnly {
		secretOpts = append(secretOpts, secrets.WithOrphanCleanup(false), secrets.WithReadOnly(true))
	}
	if ss, err := secrets.New(secretOpts...); err == nil {
		nativeStore = NewNativeCredentialStoreFor(binaryName, ss)
	} else {
		logger.V(1).Info("secrets store unavailable; native credentials will use plaintext metadata only", "error", err)
		nativeStore = NewNativeCredentialStoreFor(binaryName, nil)
	}

	return newCredentialStoreWithNativeStore(logger, nativeStore)
}

func newCredentialStoreWithNativeStore(logger logr.Logger, nativeStore *NativeCredentialStore) (*CredentialStore, error) {
	configPath := findDockerConfig()

	store := &CredentialStore{
		configPath:  configPath,
		nativeStore: nativeStore,
		logger:      logger.WithName("credential-store"),
	}

	// Load config if it exists
	if configPath != "" {
		store.logger.V(1).Info("found container auth config", "path", configPath)
		if err := store.loadConfig(); err != nil {
			store.configErr = err
			store.logger.V(1).Info("failed to load docker config, using anonymous auth",
				"path", configPath,
				"error", err.Error())
		}
	} else {
		store.logger.V(1).Info("no container auth config found, using anonymous auth")
	}

	return store, nil
}

// ConfigPath returns the discovered Docker or Podman config file path, or an
// empty string if no container auth config file was found.
func (c *CredentialStore) ConfigPath() string {
	if c == nil {
		return ""
	}
	return c.configPath
}

// ListDockerConfigEntries returns read-only, non-secret metadata for registry
// credentials discovered in the store's Docker/Podman config file. It never
// executes external credential helper binaries and never returns passwords,
// tokens, identity tokens, or raw base64 auth strings.
func (c *CredentialStore) ListDockerConfigEntries() ([]DockerCredentialEntry, error) {
	if c == nil {
		return nil, nil
	}
	if c.config == nil {
		return nil, c.configErr
	}
	return listDockerConfigEntries(c.configPath, c.config), nil
}

// ListDockerConfigEntries locates and parses the default Docker/Podman config
// file strictly read-only and returns sorted, deduplicated non-secret metadata
// entries without opening a secrets store or executing external helpers.
func ListDockerConfigEntries() ([]DockerCredentialEntry, error) {
	store, err := newCredentialStoreWithNativeStore(logr.Discard(), nil)
	if err != nil {
		return nil, err
	}
	return store.ListDockerConfigEntries()
}

// DescribeCredentialSource reports the effective credential source that
// CredentialWithSource would consult for host, in runtime precedence order:
// environment variables -> credHelpers[host] -> credsStore ->
// auths[host]/https://host -> native store -> anonymous.
//
// It inspects local configuration and metadata only: it never invokes external
// credential helper binaries and never exposes secret material. Because helper
// binaries are not executed, credHelper and credsStore entries are labeled as
// unverified along with the next fallback candidate when present.
func (c *CredentialStore) DescribeCredentialSource(host string) string {
	if c == nil {
		return "anonymous"
	}

	if os.Getenv("SCAFCTL_REGISTRY_USERNAME") != "" && os.Getenv("SCAFCTL_REGISTRY_PASSWORD") != "" {
		return "environment variable (SCAFCTL_REGISTRY_*)"
	}

	normHost := normalizeRegistryHost(host)

	if c.config != nil {
		if helper, ok := c.config.CredHelpers[normHost]; ok && strings.TrimSpace(helper) != "" {
			primary := formatDockerConfigSource(DockerAuthMechanismCredHelper, strings.TrimSpace(helper), c.configPath)
			return formatUnverifiedHelperSource(primary, c.describeHelperFallback(normHost, true))
		}

		if store := strings.TrimSpace(c.config.CredsStore); store != "" {
			primary := formatDockerConfigSource(DockerAuthMechanismCredsStore, store, c.configPath)
			return formatUnverifiedHelperSource(primary, c.describeHelperFallback(normHost, false))
		}
	}

	if staticSrc := c.describeStaticCredentialSource(normHost); staticSrc != "" {
		return staticSrc
	}

	return "anonymous"
}

func (c *CredentialStore) describeHelperFallback(normHost string, includeCredsStore bool) string {
	if includeCredsStore && c.config != nil {
		if store := strings.TrimSpace(c.config.CredsStore); store != "" {
			return formatDockerConfigSource(DockerAuthMechanismCredsStore, store, c.configPath)
		}
	}
	return c.describeStaticCredentialSource(normHost)
}

func (c *CredentialStore) describeStaticCredentialSource(normHost string) string {
	if c.config != nil {
		if entry, ok := c.config.Auths[normHost]; ok {
			if valid, _ := extractInlineAuthMetadata(entry); valid {
				return formatDockerConfigSource(DockerAuthMechanismAuths, "", c.configPath)
			}
		}

		if entry, ok := c.config.Auths["https://"+normHost]; ok {
			if valid, _ := extractInlineAuthMetadata(entry); valid {
				return formatDockerConfigSource(DockerAuthMechanismAuths, "", c.configPath)
			}
		}
	}

	if c.nativeStore != nil && c.nativeStore.HasCredential(normHost) {
		return "native store"
	}

	return ""
}

func formatUnverifiedHelperSource(primary, fallback string) string {
	if fallback != "" {
		return fmt.Sprintf("%s (unverified; fallback: %s)", primary, fallback)
	}
	return fmt.Sprintf("%s (unverified)", primary)
}

// findDockerConfig locates the docker/podman config file.
// It checks multiple locations in order of priority:
// 1. $DOCKER_CONFIG/config.json
// 2. ~/.docker/config.json
// 3. $XDG_RUNTIME_DIR/containers/auth.json (podman rootless)
// 4. ~/.config/containers/auth.json (podman)
// 5. /run/containers/$UID/auth.json (podman rootless fallback)
func findDockerConfig() string {
	// Check DOCKER_CONFIG env var first
	if dockerConfig := os.Getenv("DOCKER_CONFIG"); dockerConfig != "" {
		configPath := filepath.Join(dockerConfig, "config.json")
		if _, err := os.Stat(configPath); err == nil { //nolint:gosec // G703: path from trusted DOCKER_CONFIG env var
			return configPath
		}
	}

	homeDir, err := paths.HomeDir()
	if err != nil {
		return ""
	}

	// Check ~/.docker/config.json
	dockerPath := filepath.Join(homeDir, ".docker", "config.json")
	if _, err := os.Stat(dockerPath); err == nil {
		return dockerPath
	}

	// Check XDG_RUNTIME_DIR for podman rootless
	if xdgRuntime := os.Getenv("XDG_RUNTIME_DIR"); xdgRuntime != "" {
		podmanPath := filepath.Join(xdgRuntime, "containers", "auth.json")
		if _, err := os.Stat(podmanPath); err == nil { //nolint:gosec // G703: path from trusted XDG_RUNTIME_DIR env var
			return podmanPath
		}
	}

	// Check ~/.config/containers/auth.json (podman default)
	podmanPath := filepath.Join(homeDir, ".config", "containers", "auth.json")
	if _, err := os.Stat(podmanPath); err == nil {
		return podmanPath
	}

	// Check /run/containers/$UID/auth.json (podman rootless fallback)
	if uid := os.Getuid(); uid >= 0 {
		podmanPath := filepath.Join("/run", "containers", fmt.Sprintf("%d", uid), "auth.json")
		if _, err := os.Stat(podmanPath); err == nil {
			return podmanPath
		}
	}

	return ""
}

// loadConfig loads the docker config from disk.
func (c *CredentialStore) loadConfig() error {
	if c.configPath == "" {
		return nil
	}

	data, err := os.ReadFile(c.configPath)
	if err != nil {
		return fmt.Errorf("failed to read docker config: %w", err)
	}

	var config dockerConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("failed to parse docker config: %w", err)
	}

	c.config = &config
	c.logger.V(1).Info("loaded docker config",
		"path", c.configPath,
		"authEntries", len(config.Auths),
		"credHelpers", len(config.CredHelpers))

	return nil
}

func listDockerConfigEntries(configPath string, cfg *dockerConfig) []DockerCredentialEntry {
	if cfg == nil {
		return nil
	}

	entriesByHost := make(map[string]DockerCredentialEntry, len(cfg.CredHelpers)+len(cfg.Auths))

	// Process credHelpers first (highest precedence within container config).
	// Only keys that CredentialWithSource actually looks up (exact normalized
	// host) are considered so unusable aliases cannot shadow usable auths entries.
	helperKeys := sortedDockerConfigKeys(cfg.CredHelpers)
	for _, rawHost := range helperKeys {
		helper := strings.TrimSpace(cfg.CredHelpers[rawHost])
		if strings.TrimSpace(rawHost) == "" || helper == "" {
			continue
		}
		normHost := normalizeRegistryHost(rawHost)
		if rawHost != normHost {
			continue
		}
		if _, exists := entriesByHost[normHost]; exists {
			continue
		}
		entriesByHost[normHost] = DockerCredentialEntry{
			Host:       normHost,
			SourcePath: configPath,
			Mechanism:  DockerAuthMechanismCredHelper,
			HelperName: helper,
		}
	}

	// Process auths entries next, matching CredentialWithSource precedence:
	// when credsStore is set, it takes precedence over inline auths; otherwise
	// only valid inline auths entries matching runtime lookup keys are included.
	credsStore := strings.TrimSpace(cfg.CredsStore)
	authKeys := sortedDockerConfigKeys(cfg.Auths)
	for _, rawHost := range authKeys {
		if strings.TrimSpace(rawHost) == "" {
			continue
		}
		normHost := normalizeRegistryHost(rawHost)
		if rawHost != normHost && rawHost != "https://"+normHost {
			continue
		}
		if _, exists := entriesByHost[normHost]; exists {
			continue
		}
		if credsStore != "" {
			entriesByHost[normHost] = DockerCredentialEntry{
				Host:       normHost,
				SourcePath: configPath,
				Mechanism:  DockerAuthMechanismCredsStore,
				HelperName: credsStore,
			}
			continue
		}
		entry := cfg.Auths[rawHost]
		if valid, username := extractInlineAuthMetadata(entry); valid {
			entriesByHost[normHost] = DockerCredentialEntry{
				Host:       normHost,
				SourcePath: configPath,
				Mechanism:  DockerAuthMechanismAuths,
				Username:   username,
			}
		}
	}

	if len(entriesByHost) == 0 {
		return nil
	}

	entries := make([]DockerCredentialEntry, 0, len(entriesByHost))
	for _, entry := range entriesByHost {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b DockerCredentialEntry) int {
		return strings.Compare(a.Host, b.Host)
	})
	return entries
}

// sortedDockerConfigKeys returns map keys sorted deterministically by normalized
// host, preferring exact normalized keys over "https://"-prefixed keys and other
// aliases so deduplication matches CredentialWithSource lookup priority.
func sortedDockerConfigKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		normA := normalizeRegistryHost(a)
		normB := normalizeRegistryHost(b)
		if c := strings.Compare(normA, normB); c != 0 {
			return c
		}
		rankA := dockerConfigKeyRank(a, normA)
		rankB := dockerConfigKeyRank(b, normB)
		if rankA != rankB {
			if rankA < rankB {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return keys
}

func dockerConfigKeyRank(raw, norm string) int {
	if raw == norm {
		return 0
	}
	if raw == "https://"+norm {
		return 1
	}
	return 2
}

// extractInlineAuthMetadata reports whether entry contains inline credentials
// usable by credentialFromAuthEntry and returns the non-secret username when
// available. Passwords, identity tokens, and raw base64 auth strings are never
// returned.
func extractInlineAuthMetadata(entry dockerAuthEntry) (bool, string) {
	if entry.IdentityToken != "" {
		return true, entry.Username
	}
	if entry.Username != "" && entry.Password != "" {
		return true, entry.Username
	}
	if entry.Auth != "" {
		decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
		if err != nil {
			return false, ""
		}
		user, _, ok := strings.Cut(string(decoded), ":")
		if ok {
			return true, user
		}
	}
	return false, ""
}

func formatDockerConfigSource(mechanism, helperName, configPath string) string {
	tool := "docker"
	if configPath != "" && strings.EqualFold(filepath.Base(configPath), "auth.json") {
		tool = "podman"
	}

	label := tool + " " + mechanism
	if helperName != "" {
		label += ": " + helperName
	}

	if displayPath := shortenHomePath(configPath); displayPath != "" {
		return fmt.Sprintf("%s (%s)", label, displayPath)
	}
	return label
}

func shortenHomePath(p string) string {
	if p == "" {
		return ""
	}
	homeDir, err := paths.HomeDir()
	if err != nil || homeDir == "" {
		return p
	}
	rel, err := filepath.Rel(homeDir, p)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(rel) {
		return p
	}
	return "~" + string(filepath.Separator) + rel
}

// Credential returns the auth credential for a registry host.
// This implements the auth.CredentialFunc signature for oras-go.
func (c *CredentialStore) Credential(ctx context.Context, host string) (auth.Credential, error) {
	cred, _, err := c.CredentialWithSource(ctx, host)
	return cred, err
}

// CredentialWithSource returns the auth credential for a registry host along
// with a human-readable label describing where the credential came from
// (e.g. "environment variable", "docker credential helper (desktop)",
// "native credential store"). Returns empty source for anonymous access.
func (c *CredentialStore) CredentialWithSource(ctx context.Context, host string) (auth.Credential, string, error) {
	// Check environment variables first
	if cred := c.credentialFromEnv(); cred.Username != "" {
		c.logger.V(1).Info("using credentials from environment", "host", host)
		return cred, "environment variable", nil
	}

	if c.config == nil {
		// No Docker config available, try native credential store
		host = normalizeRegistryHost(host)
		if nativeCred := c.credentialFromNativeStore(host); nativeCred.Username != "" {
			c.logger.V(1).Info("using native credential store", "host", host)
			return nativeCred, "native credential store", nil
		}
		return auth.EmptyCredential, "", nil
	}

	// Normalize host for Docker Hub
	host = normalizeRegistryHost(host)

	// Check for credential helper specific to this host
	if helper, ok := c.config.CredHelpers[host]; ok {
		cred, err := c.credentialFromHelper(ctx, helper, host)
		if err != nil {
			c.logger.V(1).Info("credential helper failed, trying other methods",
				"helper", helper,
				"host", host,
				"error", err.Error())
		} else {
			c.logger.V(1).Info("using credential helper", "helper", helper, "host", host)
			return cred, fmt.Sprintf("docker credential helper (%s)", helper), nil
		}
	}

	// Check default credential store
	if c.config.CredsStore != "" {
		cred, err := c.credentialFromHelper(ctx, c.config.CredsStore, host)
		if err == nil && cred.Username != "" {
			c.logger.V(1).Info("using default credential store",
				"store", c.config.CredsStore, "host", host)
			return cred, fmt.Sprintf("docker credential store (%s)", c.config.CredsStore), nil
		}
	}

	// Check static auth entries
	if authEntry, ok := c.config.Auths[host]; ok {
		cred, err := c.credentialFromAuthEntry(authEntry)
		if err == nil {
			c.logger.V(1).Info("using static auth entry", "host", host)
			return cred, "docker config static auth", nil
		}
	}

	// Also try with https:// prefix for some registries
	hostWithScheme := "https://" + host
	if authEntry, ok := c.config.Auths[hostWithScheme]; ok {
		cred, err := c.credentialFromAuthEntry(authEntry)
		if err == nil {
			c.logger.V(1).Info("using static auth entry with scheme", "host", hostWithScheme)
			return cred, "docker config static auth", nil
		}
	}

	// Fall back to scafctl native credential store
	if nativeCred := c.credentialFromNativeStore(host); nativeCred.Username != "" {
		c.logger.V(1).Info("using native credential store", "host", host)
		return nativeCred, "native credential store", nil
	}

	c.logger.V(1).Info("no credentials found, using anonymous auth", "host", host)
	return auth.EmptyCredential, "", nil
}

// credentialFromEnv returns credentials from environment variables.
func (c *CredentialStore) credentialFromEnv() auth.Credential {
	username := os.Getenv("SCAFCTL_REGISTRY_USERNAME")
	password := os.Getenv("SCAFCTL_REGISTRY_PASSWORD")

	if username != "" && password != "" {
		return auth.Credential{
			Username: username,
			Password: password,
		}
	}

	return auth.EmptyCredential
}

// credentialFromAuthEntry extracts credentials from a docker auth entry.
func (c *CredentialStore) credentialFromAuthEntry(entry dockerAuthEntry) (auth.Credential, error) {
	// Check for identity token (OAuth2)
	if entry.IdentityToken != "" {
		return auth.Credential{
			RefreshToken: entry.IdentityToken,
		}, nil
	}

	// Check for explicit username/password
	if entry.Username != "" && entry.Password != "" {
		return auth.Credential{
			Username: entry.Username,
			Password: entry.Password,
		}, nil
	}

	// Decode base64 auth string
	if entry.Auth != "" {
		decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
		if err != nil {
			return auth.EmptyCredential, fmt.Errorf("failed to decode auth: %w", err)
		}

		parts := strings.SplitN(string(decoded), ":", 2)
		if len(parts) == 2 {
			return auth.Credential{
				Username: parts[0],
				Password: parts[1],
			}, nil
		}
	}

	return auth.EmptyCredential, fmt.Errorf("no valid credentials in auth entry")
}

// credentialFromHelper retrieves credentials using a docker credential helper.
func (c *CredentialStore) credentialFromHelper(ctx context.Context, helper, host string) (auth.Credential, error) {
	// Docker credential helpers are named docker-credential-<helper>
	helperName := "docker-credential-" + helper

	//nolint:gosec // Command is constructed from docker config, not user input
	cmd := exec.CommandContext(ctx, helperName, "get")
	cmd.Stdin = strings.NewReader(host)

	output, err := cmd.Output()
	if err != nil {
		return auth.EmptyCredential, fmt.Errorf("credential helper %q failed: %w", helperName, err)
	}

	var resp credHelperResponse
	if err := json.Unmarshal(output, &resp); err != nil {
		return auth.EmptyCredential, fmt.Errorf("failed to parse credential helper response: %w", err)
	}

	return auth.Credential{
		Username: resp.Username,
		Password: resp.Secret,
	}, nil
}

// normalizeRegistryHost normalizes registry hostnames for lookup.
// This handles Docker Hub's special casing.
func normalizeRegistryHost(host string) string {
	// Strip URL scheme so callers storing "ghcr.io" and credential helpers
	// sending "https://ghcr.io" resolve to the same canonical key.
	stripped := strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")

	// Docker Hub uses various hostnames and URL forms; map to the canonical
	// credential-helper key (https://index.docker.io/v1/) that Docker expects.
	switch stripped {
	case "docker.io", "registry-1.docker.io", "index.docker.io",
		"index.docker.io/v1/", "index.docker.io/v1":
		return "https://index.docker.io/v1/"
	}

	// For all other registries, return the scheme-stripped form so that
	// "ghcr.io" (stored on login) and "https://ghcr.io" (sent by Docker) match.
	return stripped
}

// credentialFromNativeStore checks the scafctl native credential store.
func (c *CredentialStore) credentialFromNativeStore(host string) auth.Credential {
	if c.nativeStore == nil {
		return auth.EmptyCredential
	}

	cred, err := c.nativeStore.GetCredential(host)
	if err != nil {
		c.logger.V(1).Info("native credential store read failed",
			"host", host,
			"error", err.Error())
		return auth.EmptyCredential
	}
	if cred == nil {
		return auth.EmptyCredential
	}

	return auth.Credential{
		Username: cred.Username,
		Password: cred.Password,
	}
}

// CredentialFunc returns an auth.CredentialFunc for use with oras-go.
func (c *CredentialStore) CredentialFunc() auth.CredentialFunc {
	return c.Credential
}
