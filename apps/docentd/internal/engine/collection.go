package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"reflect"
	"time"

	"github.com/KurtPreston/docent/libs/collectors"
	"github.com/KurtPreston/docent/libs/config/docentconfig"
	"github.com/KurtPreston/docent/libs/model"
)

// collectUnit runs one unit and merges the result into its cache slice:
// state units replace; events units accumulate (append + dedup by stable id +
// age-out beyond the lookback) and advance the watermark.
// After a successful collect it evaluates automations against newly observed
// signals and (for state units) entity state transitions.
func (e *Engine) collectUnit(ctx context.Context, u *unit) {
	now := time.Now()
	opts := &collectors.CollectOpts{
		UserdataDir: e.cfg.ConfigDir,
		Until:       now,
		// The dashboard and automations want adjacent context, not just what
		// the user wrote: PRs awaiting their review, and any pr_queries a
		// directive declares (e.g. a CI bot's backports). Both are dropped at
		// ScopeSelf, which would silently starve the autofix rules of the
		// transitions they trigger on. See TestCollectUnitRequestsInvolvedScope.
		Scope:    collectors.ScopeInvolved,
		Mode:     u.mode,
		CorrCfg:  e.corrCfg,
		CacheDir: filepath.Join(docentconfig.StateDir(), "cache"),
	}
	cutoff := now.Add(-u.lookback)
	if u.mode == collectors.ModeEvents {
		since := cutoff
		e.mu.Lock()
		if !u.watermark.IsZero() && u.watermark.After(since) {
			since = u.watermark
		}
		e.mu.Unlock()
		opts.Since = since
	} else {
		opts.Since = cutoff
	}

	d := u.directive
	if u.query != "" {
		d = withQuery(d, u.query)
	}

	e.mu.Lock()
	prevIDs := signalIDSet(u.signals)
	snapKey := u.key.Directive + "/" + string(u.mode)
	prevEntities := e.entitySnapshots[snapKey]
	seeded := e.automationSeeded[snapKey]
	prevErr := u.lastErr
	prevAlerted := u.alerted
	e.mu.Unlock()

	// Before a state unit's first collect, recover the snapshot the last run saved
	var restored map[string]model.Entity
	if !seeded && u.mode == collectors.ModeState {
		restored = e.baselines.load(snapKey)
	}

	signals, err := e.reg.CollectUnit(ctx, d, u.mode, opts)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// A unit that always outlasts its deadline never seeds, so its
		// transition rules never fire; name the cause instead of the
		// subprocess error the deadline happened to surface as.
		err = fmt.Errorf("collection did not finish within %s (raise poll.timeout): %w", time.Since(now).Round(time.Second), err)
	}
	// Report the start of an outage, but not a shutdown or caller cancellation
	alert := false
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		alert = shouldAlertCollectorError(err, prevErr, prevAlerted)
		if prevErr == "" {
			log.Printf("docentd: collector %s/%s failing: %v", u.key.Directive, u.mode, err)
		}
		if alert {
			e.alertCollectorError(ctx, u, err, now)
		}
	}

	var newSignals []model.Signal
	var nextEntities map[string]model.Entity

	e.mu.Lock()
	u.lastRun = now
	if err != nil {
		u.lastErr = err.Error()
		u.alerted = u.alerted || alert
	} else {
		u.lastErr = ""
		u.alerted = false
		if u.mode == collectors.ModeState {
			u.signals = signals
			// State units: fire signal rules for newly appearing StableIDs,
			// and transition rules against the previous entity snapshot.
			newSignals = filterNewSignals(signals, prevIDs)
			nextEntities = e.entitiesByID(signals)
			e.entitySnapshots[snapKey] = nextEntities
		} else {
			// Explicit event IDs dedupe even when a tool returns overlapping
			// windows or lacks timestamps. Legacy rows still use the watermark.
			newSignals = filterNewEventSignals(signals, prevIDs)
			u.signals = mergeEvents(u.signals, signals, cutoff)
			u.watermark = now
		}
		// The first successful collect only establishes the baseline; mark
		// it seeded so subsequent collects fire against genuinely new state.
		e.automationSeeded[snapKey] = true
	}
	if u.interval > 0 {
		u.nextDue = now.Add(u.interval)
	}
	e.mu.Unlock()

	// Persist a changed state snapshot as the baseline for the next start
	if nextEntities != nil && !reflect.DeepEqual(nextEntities, prevEntities) {
		if serr := e.baselines.save(snapKey, nextEntities); serr != nil {
			log.Printf("docentd: save transition baseline %s: %v", snapKey, serr)
		}
	}

	// Skip firing signal rules on the first successful collect of a unit
	// (seeded==false here): startup/restart would otherwise replay the whole
	// lookback window (events) or every current item (state) as "new".
	// Transition rules still compare against the snapshot saved before the
	// restart, and rules that opt in with trigger.include_existing still see
	// entities already matching.
	if err == nil && e.automations != nil {
		if seeded {
			e.evaluateAutomations(ctx, newSignals, prevEntities, nextEntities)
		} else {
			e.evaluateRestoredTransitions(ctx, restored, nextEntities)
			e.evaluateExistingEntities(ctx, nextEntities)
		}
	}
}

func filterNewEventSignals(signals []model.Signal, prev map[string]struct{}) []model.Signal {
	var out []model.Signal
	seen := make(map[string]bool, len(signals))
	for _, signal := range signals {
		if signal.StableID != "" {
			if _, exists := prev[signal.StableID]; exists || seen[signal.StableID] {
				continue
			}
			seen[signal.StableID] = true
		}
		out = append(out, signal)
	}
	return out
}
