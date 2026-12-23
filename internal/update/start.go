package update

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"
)

type StartWait struct {
	Budget, Pull, Poll time.Duration
	Report             say.Reporter
}

// Started waits until every instance is ready or has shown it can't start, and names the
// ones that can't. slow says one was still starting at the first read and all are ready now (#546).
func Started(ctx context.Context, read func(context.Context) ([]Instance, error), g StartWait) (broken []Broken, slow bool, err error) {
	budget, pull := orDuration(g.Budget, DefaultHealthWait), orDuration(g.Pull, DefaultPullWait)
	since := map[string]time.Time{}
	first, ready := true, false
	op := say.Or(g.Report, nil).Start(say.Op{Label: "checking which apps can start", Budget: budget})
	defer op.Done("")
	_, err = wait.Until(ctx, budget, orDuration(g.Poll, 5*time.Second), func(ctx context.Context) (bool, error) {
		instances, err := read(ctx)
		if err != nil {
			return false, err
		}
		waiting := 0
		var health Health
		broken = nil
		for _, inst := range instances {
			if inst.Ready {
				continue
			}
			waiting++
			if n := max(inst.Restarts, inst.InitRestarts); n >= crashloopRestarts {
				broken = append(broken, Broken{App: inst.Name, Restarts: n})
			} else if inst.Pull != "" {
				health.Waiting = append(health.Waiting, Waiting{App: inst.Name, Reason: inst.Pull})
			}
		}
		if first {
			first, slow = false, waiting > 0
		}
		due, next := pullDue(health, since, time.Now(), pull)
		since = next
		broken = append(broken, due...)
		slices.SortFunc(broken, func(a, b Broken) int { return cmp.Compare(a.App, b.App) })
		ready = waiting == 0
		return len(broken) == waiting, nil
	})
	return broken, slow && ready, err
}
