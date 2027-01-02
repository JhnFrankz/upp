package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// TimeoutErr maps a context deadline exceeded onto a structured error naming
// the tool, operation, and timeout limit. Non-timeout errors pass through
// unchanged; the %w chain preserves errors.Is detection.
func TimeoutErr(name, op string, err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	limit := adapters.UpdateTimeout
	if op == "check" {
		limit = adapters.CheckTimeout
	}
	return fmt.Errorf("%s %s timed out after %s: %w", name, op, limit, err)
}

type checkJob struct {
	index   int
	adapter adapters.Adapter
}

// safeCheck runs Detect and Check on an adapter with panic containment.
func safeCheck(ctx context.Context, a adapters.Adapter) (oc CheckOutcome) {
	var toolID, toolName string
	defer func() {
		if rec := recover(); rec != nil {
			if toolName == "" {
				toolName = a.Name()
			}
			if toolID == "" {
				toolID = toolName
			}
			oc = CheckOutcome{
				ToolID:   toolID,
				ToolName: toolName,
				Status:   StatusFailed,
				Err:      fmt.Errorf("panic during check: %v", rec),
			}
		}
	}()

	info := a.Info()
	toolID = info.ID
	if toolID == "" {
		toolID = a.Name()
	}
	toolName = info.Name
	if toolName == "" {
		toolName = a.Name()
	}

	if ctx.Err() != nil {
		return CheckOutcome{
			ToolID:   toolID,
			ToolName: toolName,
			Status:   StatusFailed,
			Err:      ctx.Err(),
		}
	}

	if !a.Detect() {
		return CheckOutcome{
			ToolID:   toolID,
			ToolName: toolName,
			Status:   StatusSkipped,
		}
	}

	updateInfo, err := a.Check(ctx)
	if err != nil {
		wrappedErr := TimeoutErr(toolName, "check", err)
		return CheckOutcome{
			ToolID:   toolID,
			ToolName: toolName,
			Status:   StatusFailed,
			Err:      wrappedErr,
			Stderr:   err.Error(),
		}
	}

	if updateInfo.UpdateAvailable {
		return CheckOutcome{
			ToolID:           toolID,
			ToolName:         toolName,
			Status:           StatusAvailable,
			CurrentVersion:   updateInfo.CurrentVersion,
			LatestVersion:    updateInfo.LatestVersion,
			UpdateAvailable:  true,
			OwnerUnavailable: updateInfo.OwnerUnavailable,
		}
	}

	return CheckOutcome{
		ToolID:           toolID,
		ToolName:         toolName,
		Status:           StatusCurrent,
		CurrentVersion:   updateInfo.CurrentVersion,
		LatestVersion:    updateInfo.LatestVersion,
		UpdateAvailable:  false,
		OwnerUnavailable: updateInfo.OwnerUnavailable,
	}
}

// Check executes concurrent version checks across the provided adapters using a
// bounded worker pool, deferred panic recovery, deterministic index slotting,
// and cooperative context cancellation.
//
// onProgress, if non-nil, is invoked sequentially as each check completes (serialized
// internally via a mutex); callers do not need to provide their own synchronization.
func (e *Engine) Check(ctx context.Context, adapterList []adapters.Adapter, onProgress func(CheckProgress)) ([]CheckOutcome, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	total := len(adapterList)
	outcomes := make([]CheckOutcome, total)
	if total == 0 {
		return outcomes, nil
	}

	var (
		cached         map[string]cachedOutcome
		checkStartedAt time.Time
	)
	if e.checkCache != nil {
		checkStartedAt = e.checkCache.now()
		cached = e.checkCache.Load(e.osName)
	}

	misses := make([]checkJob, 0, total)
	for i, a := range adapterList {
		id := adapterCheckID(a)
		if e.checkCache != nil && id != "" && !security.CheckNeedsConsent(a.Info().CheckCommand) {
			if entry, ok := cached[id]; ok {
				oc := entry.toCheckOutcome()
				outcomes[i] = oc
				if onProgress != nil {
					onProgress(CheckProgress{
						Index:   i,
						Total:   total,
						Outcome: oc,
					})
				}
				continue
			}
		}
		misses = append(misses, checkJob{index: i, adapter: a})
	}

	if len(misses) > 0 {
		workers := e.numWorkers
		if workers < 1 {
			workers = CalculateWorkerCount(runtime.NumCPU())
		}
		workerCount := min(workers, len(misses))

		jobs := make(chan checkJob, len(misses))
		for _, job := range misses {
			jobs <- job
		}
		close(jobs)

		var wg sync.WaitGroup
		var progressMu sync.Mutex

		for w := 0; w < workerCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-ctx.Done():
						return
					case job, ok := <-jobs:
						if !ok {
							return
						}
						oc := safeCheck(ctx, job.adapter)
						outcomes[job.index] = oc
						if onProgress != nil {
							progressMu.Lock()
							onProgress(CheckProgress{
								Index:   job.index,
								Total:   total,
								Outcome: oc,
							})
							progressMu.Unlock()
						}
					}
				}
			}()
		}

		wg.Wait()
	}

	if ctx.Err() != nil {
		for i, a := range adapterList {
			if outcomes[i].Status == StatusUnknown && outcomes[i].ToolID == "" {
				info := a.Info()
				toolID := info.ID
				if toolID == "" {
					toolID = a.Name()
				}
				toolName := info.Name
				if toolName == "" {
					toolName = a.Name()
				}
				outcomes[i] = CheckOutcome{
					ToolID:   toolID,
					ToolName: toolName,
					Status:   StatusFailed,
					Err:      ctx.Err(),
				}
			}
		}
		return outcomes, ctx.Err()
	}

	if e.checkCache != nil && len(misses) > 0 {
		now := e.checkCache.now()
		merged := make(map[string]cachedOutcome, len(cached)+len(misses))
		for k, v := range cached {
			merged[k] = v
		}
		updated := false
		for _, job := range misses {
			oc := outcomes[job.index]
			if oc.Status != StatusCurrent && oc.Status != StatusAvailable {
				continue
			}
			if security.CheckNeedsConsent(job.adapter.Info().CheckCommand) {
				continue
			}
			id := adapterCheckID(job.adapter)
			if id == "" {
				continue
			}
			merged[id] = cachedOutcome{
				ToolID:           oc.ToolID,
				ToolName:         oc.ToolName,
				Status:           oc.Status,
				CurrentVersion:   oc.CurrentVersion,
				LatestVersion:    oc.LatestVersion,
				UpdateAvailable:  oc.UpdateAvailable,
				OwnerUnavailable: oc.OwnerUnavailable,
				StartedAt:        checkStartedAt,
				CheckedAt:        now,
			}
			updated = true
		}
		if updated {
			e.checkCache.Save(e.osName, merged, checkStartedAt)
		}
	}

	return outcomes, nil
}
