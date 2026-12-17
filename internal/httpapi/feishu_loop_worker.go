package httpapi

import (
	"context"
	"log"
	"sync"
	"time"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
)

// A small pool shares the interactive analyzer's limiter. The database owns
// time and claims across replicas. No run enters the shared LOOP engine.
func (h *feishuHandlers) runLoops(ctx context.Context) {
	if h == nil || h.deps == nil || h.repo == nil || ctx == nil {
		return
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 2)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	sweep := func() {
		if err := h.repo.SweepFeishuLoops(); err != nil {
			log.Print("feishu private schedule cleanup failed")
		}
	}
	sweep()
	for ctx.Err() == nil {
		for len(slots) < cap(slots) && ctx.Err() == nil {
			task, found, err := h.repo.ClaimFeishuLoop()
			if err != nil {
				log.Print("feishu private schedule claim failed")
				break
			}
			if !found {
				break
			}
			slots <- struct{}{}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-slots }()
				h.executeLoop(ctx, task, h)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			sweep()
		case <-tick.C:
		}
	}
}

func (h *feishuHandlers) executeLoop(parent context.Context, v domain.FeishuLoop, runtime feishuLoopRuntime) {
	var sealed string
	defer func() {
		// Never log a panic value from a document, model or provider.
		if recover() != nil {
			log.Print("feishu private schedule execution failed")
			sealed = ""
		}
		if parent.Err() != nil {
			return
		} // another worker may retry the expired lease
		if _, err := h.repo.FinishFeishuLoop(v, sealed); err != nil {
			log.Print("feishu private schedule publication failed")
		}
	}()
	keys, err := credcrypt.FromEnv()
	var grant feishuLoopGrant
	if err != nil || keys == nil || !openLoopData(keys, v.SealedInput, loopGrantAAD(v), &grant) {
		return
	}
	ctx, cancel := context.WithTimeout(withFeishuOrigin(parent, "loop", v.ID), 3*time.Minute)
	defer cancel()
	live := func() bool {
		if ctx.Err() != nil {
			return false
		}
		current, err := h.repo.CurrentFeishuLoop(v)
		if err != nil || !current {
			return false
		}
		if !grant.valid(runtime, v) {
			if err := h.repo.RevokeFeishuLoop(v); err != nil {
				log.Print("feishu private schedule revocation failed")
			}
			return false
		}
		return true
	}
	if !live() {
		return
	}
	// Also cancel in-flight work while a slow model/runner is blocked and
	// cannot make its next cooperative liveness check.
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !live() {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	answer, err := runtime.analyzePrivate(ctx, v.OwnerUserID, grant.Input, live)
	if !live() || err != nil || answer.ResourceDigest == "" || answer.Answer == "" {
		return
	}
	encoded, err := sealLoopData(keys, answer, loopResultAAD(v))
	if err == nil && live() {
		sealed = encoded
	}
}
