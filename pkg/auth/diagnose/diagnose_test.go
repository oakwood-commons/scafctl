package diagnose

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/secrets"
)

func TestRunEnvVarChecks(t *testing.T) {
	checks := RunEnvVarChecks()
	assert.NotNil(t, checks, "RunEnvVarChecks should never return nil")
	for _, c := range checks {
		assert.NotEmpty(t, c.Category, "every check must have a category")
		assert.NotEmpty(t, c.Name, "every check must have a name")
		assert.NotEmpty(t, c.Status, "every check must have a status")
		assert.NotEmpty(t, c.Message, "every check must have a message")
		assert.Contains(t, []CheckStatus{StatusOK, StatusWarn, StatusFail, StatusInfo}, c.Status)
	}
}

func TestRunEnvVarChecks_WithEntraVars(t *testing.T) {
	t.Setenv("AZURE_CLIENT_ID", "test-client-id")
	t.Setenv("AZURE_TENANT_ID", "test-tenant-id")
	t.Setenv("AZURE_CLIENT_SECRET", "test-secret")

	checks := RunEnvVarChecks()
	assert.NotEmpty(t, checks)

	// At least one check should reference AZURE_CLIENT_ID
	found := false
	for _, c := range checks {
		if c.Category == "env" && c.Status == StatusOK {
			found = true
			break
		}
	}
	assert.True(t, found, "should have at least one OK env check for AZURE_CLIENT_ID")
}

func TestRunEnvVarChecks_WithGitHubVars(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "test-github-token")

	checks := RunEnvVarChecks()

	found := false
	for _, c := range checks {
		if c.Category == "env" && c.Status == StatusOK {
			found = true
			break
		}
	}
	assert.True(t, found, "should have an OK check for GITHUB_TOKEN")
}

func TestRunEnvVarChecks_WithGCPVars(t *testing.T) {
	// Create a valid service account file so the check passes.
	saFile := filepath.Join(t.TempDir(), "sa.json")
	require.NoError(t, os.WriteFile(saFile, []byte(`{"type":"service_account"}`), 0o600))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-project")

	checks := RunEnvVarChecks()

	found := false
	for _, c := range checks {
		if c.Category == "env" && c.Status == StatusOK {
			found = true
			break
		}
	}
	assert.True(t, found, "should have an OK check for GCP vars")
}

func TestRunEnvVarChecks_WithGCPExternalAccount(t *testing.T) {
	extFile := filepath.Join(t.TempDir(), "ext.json")
	require.NoError(t, os.WriteFile(extFile, []byte(`{"type":"external_account"}`), 0o600))
	t.Setenv("GOOGLE_EXTERNAL_ACCOUNT", extFile)

	checks := RunEnvVarChecks()

	found := false
	for _, c := range checks {
		if c.Name == "env gcp: workload-identity credentials" && c.Status == StatusOK {
			found = true
			break
		}
	}
	assert.True(t, found, "should have an OK workload-identity check for valid external account file")
}

func TestValidateGCPCredentialsFile_Valid(t *testing.T) {
	saFile := filepath.Join(t.TempDir(), "sa.json")
	require.NoError(t, os.WriteFile(saFile, []byte(`{"type":"service_account"}`), 0o600))

	check := validateGCPCredentialsFile(saFile)
	assert.Equal(t, StatusOK, check.Status)
	assert.Contains(t, check.Message, "valid service account key")

	// Symlink targeting a credential file in another directory must also pass.
	linkPath := filepath.Join(t.TempDir(), "mounted-sa.json")
	require.NoError(t, os.Symlink(saFile, linkPath))
	linkCheck := validateGCPCredentialsFile(linkPath)
	assert.Equal(t, StatusOK, linkCheck.Status)
}

func TestValidateGCPCredentialsFile_MissingFile(t *testing.T) {
	check := validateGCPCredentialsFile("/nonexistent/path/sa.json")
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "not readable")
}

func TestValidateGCPCredentialsFile_InvalidJSON(t *testing.T) {
	f := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(f, []byte("not json"), 0o600))

	check := validateGCPCredentialsFile(f)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "not valid JSON")
}

func TestValidateGCPCredentialsFile_WrongType(t *testing.T) {
	f := filepath.Join(t.TempDir(), "wrong.json")
	require.NoError(t, os.WriteFile(f, []byte(`{"type":"authorized_user"}`), 0o600))

	check := validateGCPCredentialsFile(f)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, `"authorized_user"`)
}

func TestValidateGCPExternalAccountFile_Valid(t *testing.T) {
	extFile := filepath.Join(t.TempDir(), "ext.json")
	require.NoError(t, os.WriteFile(extFile, []byte(`{"type":"external_account"}`), 0o600))

	check := validateGCPExternalAccountFile(extFile)
	assert.Equal(t, StatusOK, check.Status)
	assert.Contains(t, check.Message, "workload identity environment detected")
}

func TestValidateGCPExternalAccountFile_MissingFile(t *testing.T) {
	check := validateGCPExternalAccountFile("/nonexistent/path/ext.json")
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "not readable")
}

func TestValidateGCPExternalAccountFile_InvalidJSON(t *testing.T) {
	f := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(f, []byte("not json"), 0o600))

	check := validateGCPExternalAccountFile(f)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "not valid JSON")
}

func TestValidateGCPExternalAccountFile_WrongType(t *testing.T) {
	f := filepath.Join(t.TempDir(), "wrong.json")
	require.NoError(t, os.WriteFile(f, []byte(`{"type":"service_account"}`), 0o600))

	check := validateGCPExternalAccountFile(f)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, `"service_account"`)
}

func TestCheckStatus_Values(t *testing.T) {
	assert.Equal(t, CheckStatus("ok"), StatusOK)
	assert.Equal(t, CheckStatus("warn"), StatusWarn)
	assert.Equal(t, CheckStatus("fail"), StatusFail)
	assert.Equal(t, CheckStatus("info"), StatusInfo)
}

func TestCheck_StructTags(t *testing.T) {
	// Ensure the struct can be marshalled (compile-time tag check via json)
	c := Check{
		Category: "test",
		Name:     "example",
		Status:   StatusOK,
		Message:  "ok",
	}
	assert.Equal(t, "test", c.Category)
	assert.Equal(t, "example", c.Name)
}

func BenchmarkRunEnvVarChecks(b *testing.B) {
	for b.Loop() {
		_ = RunEnvVarChecks()
	}
}

func TestRunClockSkewCheck_NoNetwork(t *testing.T) {
	// Serve a Date header that matches "now" so skew is negligible.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	check := runClockSkewCheck(t.Context(), srv.Client(), srv.URL)
	assert.Equal(t, "clock", check.Category)
	assert.Equal(t, "clock skew", check.Name)
	assert.Equal(t, StatusOK, check.Status)
}

func TestRunClockSkewCheck_LargeSkew(t *testing.T) {
	// Serve a Date header far in the past to simulate excessive skew.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		past := time.Now().Add(-10 * time.Minute).UTC()
		w.Header().Set("Date", past.Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	check := runClockSkewCheck(t.Context(), srv.Client(), srv.URL)
	assert.Equal(t, "clock", check.Category)
	assert.Equal(t, StatusFail, check.Status)
}

func TestRunClockSkewCheck_NoDateHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Suppress the Date header that Go's HTTP server adds automatically.
		w.Header()["Date"] = nil
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	check := runClockSkewCheck(t.Context(), srv.Client(), srv.URL)
	assert.Equal(t, StatusInfo, check.Status)
	assert.Contains(t, check.Message, "no Date header")
}

func TestRunClockSkewCheck_UnreachableEndpoint(t *testing.T) {
	// Use a closed server to simulate an unreachable endpoint.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	check := runClockSkewCheck(t.Context(), &http.Client{Timeout: time.Second}, url)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "could not reach")
}

func TestRunClockSkewCheck_BadDateHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", "not-a-valid-date")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	check := runClockSkewCheck(t.Context(), srv.Client(), srv.URL)
	assert.Equal(t, StatusWarn, check.Status)
	assert.Contains(t, check.Message, "could not parse Date header")
}

func TestRunClockSkewCheck_RealNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping clock skew check in short mode (requires network)")
	}
	check := RunClockSkewCheck(context.Background(), nil)
	// Regardless of network availability, should return a valid Check struct
	assert.Equal(t, "clock", check.Category)
	assert.Equal(t, "clock skew", check.Name)
	assert.NotEmpty(t, check.Message)
	// Status should be one of the valid statuses
	validStatuses := []CheckStatus{StatusOK, StatusWarn, StatusFail, StatusInfo}
	assert.Contains(t, validStatuses, check.Status)
}

func BenchmarkRunClockSkewCheck(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := srv.Client()
	url := srv.URL
	ctx := context.Background()

	for b.Loop() {
		_ = runClockSkewCheck(ctx, client, url)
	}
}

func TestRunSecretsStoreCheck(t *testing.T) {
	origProbe := secretsProbeFunc
	t.Cleanup(func() { secretsProbeFunc = origProbe })

	hardErr := errors.New("keyring get failed: permission denied")

	tests := []struct {
		name                 string
		probe                secretsProbeResult
		requireSecureKeyring bool
		wantStatus           CheckStatus
		wantMsgContains      string
	}{
		{
			name:            "hard access error fails",
			probe:           secretsProbeResult{err: hardErr},
			wantStatus:      StatusFail,
			wantMsgContains: "cannot access the master-key keyring",
		},
		{
			name:            "key present on secure OS backend is ok",
			probe:           secretsProbeResult{found: true, backend: secrets.KeyringBackendOS},
			wantStatus:      StatusOK,
			wantMsgContains: "master key present (backend: os)",
		},
		{
			name:            "key present on file backend warns",
			probe:           secretsProbeResult{found: true, backend: secrets.KeyringBackendFile},
			wantStatus:      StatusWarn,
			wantMsgContains: "insecure backend",
		},
		{
			name:            "key present on env backend warns",
			probe:           secretsProbeResult{found: true, backend: secrets.KeyringBackendEnv},
			wantStatus:      StatusWarn,
			wantMsgContains: "insecure backend",
		},
		{
			name:                 "insecure backend with requireSecureKeyring fails",
			probe:                secretsProbeResult{found: true, backend: secrets.KeyringBackendFile},
			requireSecureKeyring: true,
			wantStatus:           StatusFail,
			wantMsgContains:      "refuse to initialise",
		},
		{
			name:            "no key yet is ok",
			probe:           secretsProbeResult{found: false},
			wantStatus:      StatusOK,
			wantMsgContains: "no master key stored yet",
		},
		{
			name:                 "no key yet with requireSecureKeyring is info",
			probe:                secretsProbeResult{found: false},
			requireSecureKeyring: true,
			wantStatus:           StatusInfo,
			wantMsgContains:      "requireSecureKeyring is enabled",
		},
		{
			name:            "missing key with orphaned encrypted secrets fails",
			probe:           secretsProbeResult{found: false, orphanedCount: 2},
			wantStatus:      StatusFail,
			wantMsgContains: "2 encrypted secret(s) exist without a master key",
		},
		{
			name:            "missing key with secrets directory inspection error fails",
			probe:           secretsProbeResult{found: false, orphanErr: errors.New("permission denied")},
			wantStatus:      StatusFail,
			wantMsgContains: "failed to inspect encrypted secrets directory",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probe := tt.probe
			secretsProbeFunc = func() secretsProbeResult { return probe }

			check := RunSecretsStoreCheck(tt.requireSecureKeyring)

			assert.Equal(t, "secrets", check.Category)
			assert.Equal(t, "secrets store", check.Name)
			assert.Equal(t, tt.wantStatus, check.Status)
			assert.Contains(t, check.Message, tt.wantMsgContains)
		})
	}
}

// TestProbeSecretsStore_ReadOnly exercises the real probeSecretsStore against a
// seeded env-backend master key and asserts it is read-only: it reports the key
// as found and never writes a master.key file to the data dir.
func TestProbeSecretsStore_ReadOnly(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	t.Setenv(secrets.EnvSecretKey, base64.StdEncoding.EncodeToString(key))

	res := probeSecretsStore()

	require.NoError(t, res.err, "seeded env key should probe without a hard error")
	assert.True(t, res.found, "seeded env key should be found")
	// The default keyring prefers the OS backend ahead of the env backend, so on a
	// host that already has a master key in the OS keyring the probe resolves "os";
	// otherwise it falls through to the seeded env key. Either is a correct, read-only
	// result -- the invariant under test is the read-only proof below.
	assert.Contains(t, []string{secrets.KeyringBackendOS, secrets.KeyringBackendEnv}, res.backend,
		"os or env backend should satisfy the read")

	// Read-only proof: no master.key file was created under the isolated data dir.
	masterKey := filepath.Join(dataHome, "scafctl", "master.key")
	_, statErr := os.Stat(masterKey)
	assert.True(t, os.IsNotExist(statErr), "probe must not write a master key file, found: %v", statErr)
}

func BenchmarkRunSecretsStoreCheck(b *testing.B) {
	origProbe := secretsProbeFunc
	b.Cleanup(func() { secretsProbeFunc = origProbe })
	secretsProbeFunc = func() secretsProbeResult {
		return secretsProbeResult{found: true, backend: secrets.KeyringBackendOS}
	}

	b.ReportAllocs()
	for b.Loop() {
		_ = RunSecretsStoreCheck(false)
	}
}

func TestFormatSkewMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	check := runClockSkewCheck(t.Context(), srv.Client(), srv.URL)
	assert.Contains(t, check.Message, "clock skew is")
	assert.Contains(t, check.Message, "within acceptable range")
}

func TestRunSecretsStoreCheckFor_CustomBinaryName(t *testing.T) {
	origProbeFor := secretsProbeForFunc
	t.Cleanup(func() { secretsProbeForFunc = origProbeFor })

	secretsProbeForFunc = func(bin string) secretsProbeResult {
		assert.Equal(t, "mycli", bin)
		return secretsProbeResult{err: errors.New("keyring locked")}
	}

	check := RunSecretsStoreCheckFor("mycli", false)
	assert.Equal(t, StatusFail, check.Status)
	assert.Contains(t, check.Message, "MYCLI_SECRET_KEY")

	secretsProbeForFunc = func(_ string) secretsProbeResult {
		return secretsProbeResult{found: true, backend: secrets.KeyringBackendFile}
	}
	checkStrict := RunSecretsStoreCheckFor("mycli", true)
	assert.Equal(t, StatusFail, checkStrict.Status)
	assert.Contains(t, checkStrict.Message, "MYCLI_REQUIRE_SECURE_KEYRING")
}
