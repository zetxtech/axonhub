// Responsibility: Run bounded native plugin channel probes independently of the short UI bridge deadline.
// Related files:
//
//	internal/server/gql/plugin_channel_probe.go
//	internal/server/gql/plugin_fetch.go
//
// Background requests retain their original user, plugin and channel permissions.
package gql

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/plugin"
)

const (
	channelProbeJobTimeout    = 120 * time.Second
	channelProbeJobRetention  = 3 * time.Minute
	maxChannelProbeJobs       = 16
	maxActiveProbeJobsPerUser = 2
)

type channelProbeJob struct {
	userID         int
	installationID int
	packageSHA     string
	done           bool
	result         map[string]any
	err            error
}

type channelProbeJobs struct {
	mu   sync.Mutex
	jobs map[string]*channelProbeJob
}

func authorizeChannelProbeJob(ctx context.Context, row *plugin.LoadedPlugin) (int, error) {
	user, ok := contexts.GetUser(ctx)
	if !ok || user == nil {
		return 0, probeError("PERMISSION_DENIED", "channel access is not granted")
	}
	delegated, err := authz.DelegatePlugin(ctx, row.ID, pluginCallCeiling(row.GrantedPermissions))
	if err != nil || !authz.HasScope(delegated, scopes.ScopeReadChannels) || !authz.HasScope(delegated, scopes.ScopeWriteChannels) {
		return 0, probeError("PERMISSION_DENIED", "channel access is not granted")
	}
	return user.ID, nil
}

func channelProbeJobEnvelope(status int, payload any) map[string]any {
	body, _ := json.Marshal(payload)
	return map[string]any{"status": status, "headers": map[string]string{"content-type": "application/json"}, "body": string(body)}
}

func (h *pluginFetchHandler) startChannelProbe(ctx context.Context, row *plugin.LoadedPlugin, input pluginChannelProbe) (map[string]any, error) {
	userID, err := authorizeChannelProbeJob(ctx, row)
	if err != nil {
		return nil, err
	}
	id := uuid.NewString()
	store := &h.probeJobs
	store.mu.Lock()
	if store.jobs == nil {
		store.jobs = make(map[string]*channelProbeJob)
	}
	active := 0
	for _, job := range store.jobs {
		if job.userID == userID && !job.done {
			active++
		}
	}
	if len(store.jobs) >= maxChannelProbeJobs || active >= maxActiveProbeJobsPerUser {
		store.mu.Unlock()
		return nil, probeError("LIMIT_EXCEEDED", "too many background channel probes")
	}
	job := &channelProbeJob{userID: userID, installationID: row.ID, packageSHA: row.PackageSHA256}
	store.jobs[id] = job
	store.mu.Unlock()

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), channelProbeJobTimeout)
	go func() {
		defer cancel()
		defer func() {
			store.mu.Lock()
			job.done = true
			if recover() != nil {
				job.err = probeError("INVALID_STATE", "background channel probe failed")
				job.result = nil
			}
			store.mu.Unlock()
			time.AfterFunc(channelProbeJobRetention, func() { store.mu.Lock(); delete(store.jobs, id); store.mu.Unlock() })
		}()
		result, err := h.channelProbe(runCtx, row, input)
		store.mu.Lock()
		job.result, job.err = result, err
		store.mu.Unlock()
	}()
	return channelProbeJobEnvelope(http.StatusAccepted, map[string]string{"jobID": id}), nil
}

func (h *pluginFetchHandler) pollChannelProbe(ctx context.Context, row *plugin.LoadedPlugin, id string) (map[string]any, error) {
	userID, err := authorizeChannelProbeJob(ctx, row)
	if err != nil {
		return nil, err
	}
	if _, err = uuid.Parse(id); err != nil {
		return nil, probeError("INVALID_ARGUMENT", "invalid channel probe job")
	}
	store := &h.probeJobs
	store.mu.Lock()
	defer store.mu.Unlock()
	job := store.jobs[id]
	if job == nil || job.userID != userID || job.installationID != row.ID || job.packageSHA != row.PackageSHA256 {
		return nil, probeError("NOT_FOUND", "channel probe job not found")
	}
	if !job.done {
		return channelProbeJobEnvelope(http.StatusAccepted, map[string]string{"jobID": id}), nil
	}
	if job.err != nil {
		return nil, job.err
	}
	return channelProbeJobEnvelope(http.StatusOK, map[string]any{"result": job.result}), nil
}
