package worker

import (
	"context"
	"errors"
	"testing"

	"digital-mirror/backend/search"
	"digital-mirror/backend/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPluginRunnerGate: a task the gate refuses does not run, and its error
// is the outcome of the task (a search quota: the worker puts it back). The
// gate is asked for every task; a backfill is a task below the watch list.
func TestPluginRunnerGate(t *testing.T) {
	refused := errors.Join(errors.New("credit at its reserve"), search.ErrQuota)
	var asked []storage.CollectionTask
	r := PluginRunner{Gate: func(_ context.Context, task storage.CollectionTask) error {
		asked = append(asked, task)
		if Backfill(task) {
			return refused
		}
		return nil
	}}
	backfill := storage.CollectionTask{ID: 1, Plugin: "no such plugin", Priority: 30}
	out, err := r.Run(context.Background(), backfill)
	require.ErrorIs(t, err, search.ErrQuota)
	assert.Equal(t, Outcome{}, out)

	// The watch list's task passes the gate, and goes on to its plugin.
	watch := storage.CollectionTask{ID: 2, Plugin: "no such plugin", Priority: watchPriority}
	_, err = r.Run(context.Background(), watch)
	require.Error(t, err)
	assert.NotErrorIs(t, err, search.ErrQuota, "it went past the gate, to the lookup of its plugin")
	assert.Len(t, asked, 2)
}
