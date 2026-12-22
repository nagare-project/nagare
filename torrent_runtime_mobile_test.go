//go:build android || ios

package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/store"
)

func TestNewTorrentEngineReturnsUntypedNilOnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)

	rt, err := newTorrentEngine(st, "   ", "", "", "", &streamBaseHolder{})
	require.Error(t, err)
	assert.True(t, rt == nil, "failed newTorrentEngine must return untyped nil Runtime interface")
}
