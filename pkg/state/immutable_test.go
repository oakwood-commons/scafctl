// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVerifyImmutables(t *testing.T) {
	immutableResolvers := []*resolver.Resolver{
		{Name: "cluster_id", Type: "string", Immutable: true},
	}

	t.Run("nil state data is a no-op", func(t *testing.T) {
		err := VerifyImmutables(nil, resolver.NewContext(), immutableResolvers)
		assert.NoError(t, err)
	})

	t.Run("nil immutables map is a no-op", func(t *testing.T) {
		sd := &Data{}
		err := VerifyImmutables(sd, resolver.NewContext(), immutableResolvers)
		assert.NoError(t, err)
	})

	t.Run("matching value passes", func(t *testing.T) {
		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-1234",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		sd.Resolvers["cluster_id"] = &PersistedEntry{
			Immutable: true,
			Value:     "uuid-1234",
			Type:      "string",
			CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		}

		err := VerifyImmutables(sd, rctx, immutableResolvers)
		assert.NoError(t, err)
	})

	t.Run("different value errors", func(t *testing.T) {
		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-CHANGED",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		sd.Resolvers["cluster_id"] = &PersistedEntry{
			Immutable: true,
			Value:     "uuid-1234",
			Type:      "string",
			CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		}

		err := VerifyImmutables(sd, rctx, immutableResolvers)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrImmutableEntry)
		assert.Contains(t, err.Error(), "cluster_id")
		assert.Contains(t, err.Error(), "state delete")
	})

	t.Run("does not mutate state (no locking of new immutables)", func(t *testing.T) {
		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-1234",
			Status: resolver.ExecutionStatusSuccess,
		})

		// No existing immutable entry -- VerifyImmutables must NOT create one.
		sd := NewData()

		err := VerifyImmutables(sd, rctx, immutableResolvers)
		assert.NoError(t, err)
		assert.NotContains(t, sd.Resolvers, "cluster_id", "verify must not lock new immutables")
	})

	t.Run("non-immutable resolver is ignored", func(t *testing.T) {
		rctx := resolver.NewContext()
		rctx.SetResult("env", &resolver.ExecutionResult{
			Value:  "prod",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		sd.Resolvers["env"] = &PersistedEntry{
			Immutable: true,
			Value:     "dev",
			Type:      "string",
			CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		}
		resolvers := []*resolver.Resolver{
			{Name: "env", Type: "string", Immutable: false},
		}

		err := VerifyImmutables(sd, rctx, resolvers)
		assert.NoError(t, err, "non-immutable resolvers are never verified")
	})

	t.Run("failed resolver result is skipped", func(t *testing.T) {
		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-CHANGED",
			Status: resolver.ExecutionStatusFailed,
		})

		sd := NewData()
		sd.Resolvers["cluster_id"] = &PersistedEntry{
			Immutable: true,
			Value:     "uuid-1234",
			Type:      "string",
			CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		}

		err := VerifyImmutables(sd, rctx, immutableResolvers)
		assert.NoError(t, err, "non-successful resolver results must not be verified")
	})
}

func TestPersistResolvers(t *testing.T) {
	t.Run("nil state data is a no-op", func(t *testing.T) {
		err := PersistResolvers(nil, resolver.NewContext(), nil, nil)
		assert.NoError(t, err)
	})

	t.Run("persist-only resolver is recorded and overwritten each run", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "token", Type: "string", Persist: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "first",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)

		entry := sd.Resolvers["token"]
		assert.NotNil(t, entry)
		assert.Equal(t, "first", entry.Value)
		assert.False(t, entry.Immutable)
		firstCreated := entry.CreatedAt

		// Second run with a different value overwrites, preserving CreatedAt.
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "second",
			Status: resolver.ExecutionStatusSuccess,
		})
		err = PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)

		entry = sd.Resolvers["token"]
		assert.Equal(t, "second", entry.Value)
		assert.Equal(t, firstCreated, entry.CreatedAt, "persist-only preserves CreatedAt")
	})

	t.Run("immutable resolver locks on first run and verifies on later runs", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Immutable: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-1234",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)
		assert.True(t, sd.Resolvers["cluster_id"].Immutable)
		assert.Equal(t, "uuid-1234", sd.Resolvers["cluster_id"].Value)

		// Same value on a subsequent run passes.
		err = PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)

		// A changed value errors.
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-CHANGED",
			Status: resolver.ExecutionStatusSuccess,
		})
		err = PersistResolvers(sd, rctx, resolvers, nil)
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrImmutableEntry)
	})

	t.Run("promoting a persist-only entry to immutable locks the current value", func(t *testing.T) {
		// First record a persist-only entry.
		persistOnly := []*resolver.Resolver{
			{Name: "token", Type: "string", Persist: true},
		}
		rctx := resolver.NewContext()
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "first",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, persistOnly, nil)
		assert.NoError(t, err)
		assert.False(t, sd.Resolvers["token"].Immutable)
		firstCreated := sd.Resolvers["token"].CreatedAt

		// Now the resolver is switched to immutable and resolves to a new value.
		// The existing non-immutable entry must be locked to the current value,
		// NOT verified against (which would spuriously error).
		immutable := []*resolver.Resolver{
			{Name: "token", Type: "string", Immutable: true},
		}
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "second",
			Status: resolver.ExecutionStatusSuccess,
		})
		err = PersistResolvers(sd, rctx, immutable, nil)
		assert.NoError(t, err)

		entry := sd.Resolvers["token"]
		assert.True(t, entry.Immutable, "entry is now locked")
		assert.Equal(t, "second", entry.Value, "current value is locked, not the prior one")
		assert.Equal(t, firstCreated, entry.CreatedAt, "CreatedAt is preserved on promotion")

		// A later run with a changed value now errors against the locked entry.
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "third",
			Status: resolver.ExecutionStatusSuccess,
		})
		err = PersistResolvers(sd, rctx, immutable, nil)
		assert.ErrorIs(t, err, ErrImmutableEntry)
	})

	t.Run("switching an immutable entry to persist-only does not downgrade the lock", func(t *testing.T) {
		// First lock an immutable entry.
		immutable := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Immutable: true},
		}
		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-locked",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, immutable, nil)
		assert.NoError(t, err)
		assert.True(t, sd.Resolvers["cluster_id"].Immutable)
		lockedCreated := sd.Resolvers["cluster_id"].CreatedAt
		lockedUpdated := sd.Resolvers["cluster_id"].UpdatedAt

		// The resolver is switched to persist-only and resolves to a new value.
		// The existing immutable lock must be left untouched (no silent unlock,
		// no value overwrite).
		persistOnly := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Persist: true},
		}
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-CHANGED",
			Status: resolver.ExecutionStatusSuccess,
		})
		err = PersistResolvers(sd, rctx, persistOnly, nil)
		assert.NoError(t, err)

		entry := sd.Resolvers["cluster_id"]
		assert.True(t, entry.Immutable, "immutable lock is preserved")
		assert.Equal(t, "uuid-locked", entry.Value, "locked value is not overwritten")
		assert.Equal(t, lockedCreated, entry.CreatedAt, "CreatedAt is unchanged")
		assert.Equal(t, lockedUpdated, entry.UpdatedAt, "UpdatedAt is unchanged")
	})

	t.Run("immutable implies persist even without persist flag", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Immutable: true, Persist: false},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-1234",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)
		assert.Contains(t, sd.Resolvers, "cluster_id")
	})

	t.Run("plain resolver is not recorded", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "env", Type: "string"},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("env", &resolver.ExecutionResult{
			Value:  "prod",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)
		assert.NotContains(t, sd.Resolvers, "env")
	})

	t.Run("skipped or failed results are not recorded", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "token", Type: "string", Persist: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("token", &resolver.ExecutionResult{
			Value:  "value",
			Status: resolver.ExecutionStatusFailed,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, nil)
		assert.NoError(t, err)
		assert.NotContains(t, sd.Resolvers, "token")
	})

	t.Run("skip prevents locking a new immutable on first run", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Immutable: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-1234",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		err := PersistResolvers(sd, rctx, resolvers, map[string]bool{"cluster_id": true})
		assert.NoError(t, err)
		assert.NotContains(t, sd.Resolvers, "cluster_id", "skipped resolver must not lock a new value")
	})

	t.Run("skip still verifies an existing lock and detects drift", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "cluster_id", Type: "string", Immutable: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("cluster_id", &resolver.ExecutionResult{
			Value:  "uuid-CHANGED",
			Status: resolver.ExecutionStatusSuccess,
		})

		sd := NewData()
		sd.Resolvers["cluster_id"] = &PersistedEntry{
			Immutable: true,
			Value:     "uuid-1234",
			Type:      "string",
		}

		err := PersistResolvers(sd, rctx, resolvers, map[string]bool{"cluster_id": true})
		assert.Error(t, err)
		assert.ErrorIs(t, err, ErrImmutableEntry)
	})

	t.Run("sensitive and credential-backed resolvers never persist raw values", func(t *testing.T) {
		resolvers := []*resolver.Resolver{
			{Name: "sens_tok", Type: "string", Persist: true, Sensitive: true},
			{Name: "cred_pin", Type: "int", Immutable: true},
		}

		rctx := resolver.NewContext()
		rctx.SetResult("sens_tok", &resolver.ExecutionResult{
			Value:  "live-sensitive-secret-1234",
			Status: resolver.ExecutionStatusSuccess,
		})
		rctx.SetResult("cred_pin", &resolver.ExecutionResult{
			Value:            42,
			Status:           resolver.ExecutionStatusSuccess,
			CredentialBacked: true,
		})

		sd := NewData()
		require.NoError(t, PersistResolvers(sd, rctx, resolvers, nil))
		assert.Equal(t, "[REDACTED]", sd.Resolvers["sens_tok"].Value)
		assert.Equal(t, "[REDACTED]", sd.Resolvers["cred_pin"].Value)

		// Subsequent VerifyImmutables and PersistResolvers succeed with rotated live secret
		rctx.SetResult("cred_pin", &resolver.ExecutionResult{
			Value:            99,
			Status:           resolver.ExecutionStatusSuccess,
			CredentialBacked: true,
		})
		require.NoError(t, VerifyImmutables(sd, rctx, resolvers))
		require.NoError(t, PersistResolvers(sd, rctx, resolvers, nil))
		assert.Equal(t, "[REDACTED]", sd.Resolvers["cred_pin"].Value)
	})
}

func TestCheckMissingLocks(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "project_id", Immutable: true},
		{Name: "cluster_id", Immutable: true},
		{Name: "region"},
		nil,
	}
	// lockless is the shape of an intent document: parameters, no createdAt.
	lockless := func() *Data {
		d := NewData()
		d.Parameters["env"] = "prod"
		return d
	}
	loaded := func(d *Data) *LoadResult {
		return &LoadResult{Data: d, Loaded: true, LoadedParams: len(d.Parameters), Location: "intent.json", Provider: "file"}
	}
	withCreatedAt := lockless()
	withCreatedAt.Metadata.CreatedAt = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	persistOnly := lockless()
	persistOnly.Resolvers["project_id"] = &PersistedEntry{Value: "p-1"}
	persistOnly.Resolvers["cluster_id"] = &PersistedEntry{Value: "c-1", Immutable: true}
	allLocked := lockless()
	allLocked.Resolvers["project_id"] = &PersistedEntry{Value: "p-1", Immutable: true}
	allLocked.Resolvers["cluster_id"] = &PersistedEntry{Value: "c-1", Immutable: true}

	tests := []struct {
		name    string
		lr      *LoadResult
		wantErr []string // immutable resolvers reported missing; nil means no error
	}{
		{name: "nil load result", lr: nil},
		{name: "skipped load", lr: &LoadResult{Skipped: true}},
		{name: "nothing loaded (save-only config)", lr: &LoadResult{Data: lockless(), LoadedParams: 1}},
		{name: "loaded without data", lr: &LoadResult{Loaded: true, LoadedParams: 1}},
		{name: "a full state file never trips, even for a newly added immutable resolver", lr: loaded(withCreatedAt)},
		{name: "a first run (no parameters) never trips", lr: loaded(NewData())},
		{
			name:    "a lock-less document with parameters reports every unlocked immutable resolver, sorted",
			lr:      loaded(lockless()),
			wantErr: []string{"cluster_id", "project_id"},
		},
		{name: "a persist-only entry is not a lock", lr: loaded(persistOnly), wantErr: []string{"project_id"}},
		{name: "every immutable resolver locked", lr: loaded(allLocked)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckMissingLocks(tt.lr, resolvers)
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			var missing *MissingLocksError
			if assert.ErrorAs(t, err, &missing) {
				assert.Equal(t, tt.wantErr, missing.Resolvers)
				assert.Equal(t, "intent.json", missing.Location)
				assert.Equal(t, "file", missing.Provider)
			}
		})
	}

	t.Run("a solution without immutable resolvers never trips", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, CheckMissingLocks(loaded(lockless()), []*resolver.Resolver{{Name: "region"}}))
	})
}

func BenchmarkCheckMissingLocks(b *testing.B) {
	resolvers := make([]*resolver.Resolver, 0, 50)
	for i := range 50 {
		resolvers = append(resolvers, &resolver.Resolver{Name: fmt.Sprintf("r%d", i), Immutable: i%2 == 0})
	}
	d := NewData()
	d.Parameters["env"] = "prod"
	lr := &LoadResult{Data: d, Loaded: true, LoadedParams: 1, Location: "intent.json"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CheckMissingLocks(lr, resolvers)
	}
}

func TestCheckClearImmutables(t *testing.T) {
	t.Parallel()

	assert.NoError(t, CheckClearImmutables(nil, false))
	assert.NoError(t, CheckClearImmutables(&Data{}, false))

	sd := &Data{
		Resolvers: map[string]*PersistedEntry{
			"b_key": {Value: "1", Immutable: true},
			"a_key": {Value: "2", Immutable: true},
			"mut":   {Value: "3", Immutable: false},
		},
	}
	err := CheckClearImmutables(sd, false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrImmutableEntry)
	assert.Contains(t, err.Error(), "a_key, b_key")

	assert.NoError(t, CheckClearImmutables(sd, true))
}
