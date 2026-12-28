# secrets

Package `secrets` provides secure secret storage operations using AES-256-GCM encryption with OS keychain integration for master key management.

## Overview

The package uses a hybrid approach for secret storage:

- **Master encryption key** is stored via a three-tier fallback chain: the OS keychain, then the `SCAFCTL_SECRET_KEY` environment variable, then a `master.key` file (mode `0600`) in the data directory
- **Secrets** are encrypted with AES-256-GCM and stored as individual files

This allows for storing large secrets (e.g., authentication tokens up to ~100KB) that wouldn't fit in the OS keychain directly, while still leveraging secure key storage.

## Installation

```go
import "github.com/oakwood-commons/scafctl/pkg/secrets"
```

## Quick Start

```go
package main

import (
    "context"
    "log"

    "github.com/oakwood-commons/scafctl/pkg/secrets"
)

func main() {
    // Create a new store with default options
    store, err := secrets.New()
    if err != nil {
        log.Fatal(err)
    }

    ctx := context.Background()

    // Store a secret
    err = store.Set(ctx, "my-api-key", []byte("sk-1234567890abcdef"))
    if err != nil {
        log.Fatal(err)
    }

    // Retrieve a secret
    value, err := store.Get(ctx, "my-api-key")
    if err != nil {
        log.Fatal(err)
    }
    log.Printf("Secret: %s", value)

    // List all secrets
    names, err := store.List(ctx)
    if err != nil {
        log.Fatal(err)
    }
    log.Printf("Secrets: %v", names)

    // Check if a secret exists
    exists, err := store.Exists(ctx, "my-api-key")
    if err != nil {
        log.Fatal(err)
    }
    log.Printf("Exists: %v", exists)

    // Delete a secret
    err = store.Delete(ctx, "my-api-key")
    if err != nil {
        log.Fatal(err)
    }
}
```

## Configuration Options

### Custom Secrets Directory

```go
store, err := secrets.New(
    secrets.WithSecretsDir("/custom/path/to/secrets"),
)
```

### Custom Keyring (for testing)

```go
mockKeyring := secrets.NewMockKeyring()
store, err := secrets.New(
    secrets.WithKeyring(mockKeyring),
)
```

### With Logger

```go
import "github.com/go-logr/zapr"

logger := zapr.NewLogger(zapLogger)
store, err := secrets.New(
    secrets.WithLogger(logger),
)
```

## Storage Locations

| Platform | Default Secrets Directory |
|----------|---------------------------|
| Linux    | `~/.local/share/scafctl/secrets/` (or `$XDG_DATA_HOME/scafctl/secrets/`) |
| macOS    | `~/.local/share/scafctl/secrets/` |
| Windows  | `%LOCALAPPDATA%\scafctl\secrets\` |

Override with the `SCAFCTL_SECRETS_DIR` environment variable.

## Secret Name Rules

- **Allowed characters:** `a-z`, `A-Z`, `0-9`, `-`, `_`, `.`
- **Length:** 1-255 characters
- **Cannot** start with `.` or `-`
- **Cannot** contain `..`
- **Case-sensitive**

Valid examples: `my-api-key`, `AWS_SECRET_KEY`, `config.prod.v2`

Invalid examples: `.hidden`, `-invalid`, `my..secret`

## Encryption Details

### Master Key

- **Algorithm:** 256-bit random key (32 bytes)
- **Storage:** a three-tier fallback chain, tried in order:
  1. **OS keychain** (service: `scafctl`, account: `master-key`) -- most secure.
  2. **`SCAFCTL_SECRET_KEY` environment variable** (base64-encoded) -- explicit intent, e.g. CI.
  3. **`master.key` file** (mode `0600`, in the data directory) -- automatic last-resort fallback so first-run works on headless/WSL/CI Linux (where `org.freedesktop.secrets` is absent) and headless or isolated macOS sessions (where no default user keychain exists).
- **`requireSecureKeyring`** (config `settings.requireSecureKeyring` / `SCAFCTL_REQUIRE_SECURE_KEYRING`): when enabled, initialization fails rather than silently degrading to the env or file backend.

### Secret Files

- **Algorithm:** AES-256-GCM (authenticated encryption)
- **File format:** `[version:1 byte][nonce:12 bytes][ciphertext+tag:N bytes]`
- **File extension:** `.enc`
- **Permissions:** Files `0600`, Directory `0700`

### Plaintext Metadata Sidecar (`metadata.json`)

- **Purpose:** Stores optional non-sensitive `description`, `tags` (`key=value`), `createdAt`, and `updatedAt` timestamps so `secrets list` and MCP `secrets_list` can display and filter secret metadata without decrypting `.enc` files or accessing the OS keychain.
- **File format:** JSON (`metadata.json` in the secrets directory), written atomically with `0600` permissions under the store mutex.
- **Security note:** Metadata is stored in **plaintext** and is never encrypted. Never store secret values, tokens, or passwords in `Description` or `Tags`.
- **Lifecycle:** Entries are pruned automatically on `Delete` and orphan cleanup (`deleteAllSecrets`), and `MetadataStore` is an optional extension interface so custom `Store` embedders remain 100% source-compatible.

## Error Handling

```go
import "errors"

value, err := store.Get(ctx, "my-secret")
if err != nil {
    switch {
    case errors.Is(err, secrets.ErrNotFound):
        // Secret doesn't exist
    case errors.Is(err, secrets.ErrInvalidName):
        // Invalid secret name
    case errors.Is(err, secrets.ErrCorrupted):
        // Secret file is corrupted (auto-deleted)
    case errors.Is(err, secrets.ErrKeyringAccess):
        // Cannot access OS keychain
    case errors.Is(err, secrets.ErrKeyringUnavailable):
        // OS keyring provider is entirely absent (e.g. no Secret Service on
        // headless/WSL/CI Linux, or no default user keychain on headless/isolated
        // macOS); the chain falls through to the env/file backend automatically,
        // so this is normally handled internally.
    default:
        // Other error (filesystem, etc.)
    }
}
```

## Testing

### Using MockStore

```go
func TestMyFunction(t *testing.T) {
    store := secrets.NewMockStore()
    
    // Pre-populate data
    store.Data["api-key"] = []byte("test-value")
    
    // Inject errors
    store.GetErr = errors.New("simulated error")
    
    // Test your code
    result, err := myFunction(store)
    
    // Verify calls
    assert.Equal(t, []string{"api-key"}, store.GetCalls)
}
```

### Using MockKeyring

```go
func TestWithCustomKeyring(t *testing.T) {
    keyring := secrets.NewMockKeyring()
    
    store, err := secrets.New(
        secrets.WithSecretsDir(t.TempDir()),
        secrets.WithKeyring(keyring),
    )
    require.NoError(t, err)
    
    // Test your code
}
```

## CI/CD Considerations

In CI environments where OS keychain access is unavailable:

1. **Recommended -- set an explicit key.** Set `SCAFCTL_SECRET_KEY` with a
   base64-encoded 32-byte key so the master key is stable across runs:

   ```bash
   export SCAFCTL_SECRET_KEY=$(openssl rand -base64 32)
   ```

   The store falls back to this key automatically (the `env` backend).

2. **Automatic file fallback.** If neither the OS keychain nor
   `SCAFCTL_SECRET_KEY` is available, the store transparently generates and
   persists a `master.key` file (mode `0600`) in the data directory. This means
   first-run on headless/WSL/CI Linux (where `org.freedesktop.secrets` is
   absent) or headless/isolated macOS sessions (where no default user keychain
   exists) no longer fails hard. Note that a per-run ephemeral filesystem will
   generate a fresh key each run, so prefer option 1 when secrets must survive
   across CI jobs.

3. **Enforce secure storage.** To *require* the OS keychain and fail rather than
   silently degrade to the env/file backend, enable
   `settings.requireSecureKeyring` (or `SCAFCTL_REQUIRE_SECURE_KEYRING`).

## Thread and Process Safety

All Store and MetadataStore operations are safe for concurrent use across goroutines and separate OS processes sharing a secrets directory (mutations serialize through an advisory directory lock).

## Benchmarks

Run benchmarks with:

```bash
go test -bench=. -benchmem ./pkg/secrets/...
```

Example results:

```
BenchmarkEncrypt/100B-10          500000    2345 ns/op   42.65 MB/s
BenchmarkEncrypt/1KB-10           200000    5678 ns/op  180.23 MB/s
BenchmarkEncrypt/100KB-10          10000  123456 ns/op  810.12 MB/s
BenchmarkDecrypt/100B-10          500000    1234 ns/op   81.04 MB/s
BenchmarkDecrypt/1KB-10           200000    4567 ns/op  224.53 MB/s
```

## API Reference

### Store and MetadataStore Interfaces

```go
type Store interface {
    Get(ctx context.Context, name string) ([]byte, error)
    Set(ctx context.Context, name string, value []byte) error
    Delete(ctx context.Context, name string) error
    List(ctx context.Context) ([]string, error)
    Exists(ctx context.Context, name string) (bool, error)
    Rotate(ctx context.Context) error
    KeyringBackend() string
}

type MetadataStore interface {
    GetMetadata(ctx context.Context, name string) (SecretMetadata, error)
    SetMetadata(ctx context.Context, name string, meta SecretMetadata) error
    ListMetadata(ctx context.Context) (map[string]SecretMetadata, error)
}
```

### Constructors and Context Helpers

```go
func New(opts ...Option) (Store, error)
func NewLazy(opts ...Option) Store
func ListNamesReadOnly(ctx context.Context, opts ...Option) ([]string, error)
func ListMetadataReadOnly(ctx context.Context, opts ...Option) (map[string]SecretMetadata, error)
func ParseTags(rawTags []string) (map[string]string, error)
func ParseTagFilters(rawTags []string) (map[string]string, error)
func WithStore(ctx context.Context, store Store) context.Context
func FromContext(ctx context.Context) Store
func UsableContextStore(ctx context.Context, binaryName string) Store
func IsAutoScoped(st Store) bool
func SatisfiesSecureKeyring(st Store, requireSecure bool) bool
func ReadOnlyView(st Store) Store
```

### Options

```go
func WithBinaryName(name string) Option
func WithSecretsDir(dir string) Option
func WithKeyring(kr Keyring) Option
func WithLogger(logger logr.Logger) Option
func WithRequireSecureKeyring(require bool) Option
func WithOrphanCleanup(clean bool) Option
func WithReadOnly(readOnly bool) Option
func WithAutoScoped(autoScoped bool) Option
```

### Embedder Naming Helpers

```go
func SecretKeyEnvVar(binaryName string) string
func DirEnvVar(binaryName string) string
func RequireSecureKeyringEnvVar(binaryName string) string
func KeyringServiceFor(binaryName string) string
func InternalSecretPrefixFor(binaryName string) string
func SecretTypeFor(name, prefix string) string
func ListSecretItems(names []string, includeInternal bool, binaryName string) []SecretListItem
```

### Errors

```go
var (
    ErrNotFound      = errors.New("secret not found")
    ErrInvalidName   = errors.New("invalid secret name")
    ErrCorrupted     = errors.New("secret is corrupted")
    ErrKeyringAccess = errors.New("cannot access keyring")
)
```
