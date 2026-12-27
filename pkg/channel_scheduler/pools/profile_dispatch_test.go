package pools

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProfileChangeBetweenSelectionAndDispatch(t *testing.T) {
	for _, cause := range []string{"new_route", "rotated_credential", "expired", "no_target", "role_changed", "new_loss"} {
		t.Run(cause, func(t *testing.T) {
			b, s := NewBook(), DefaultSettings()
			p := testPlan(Rapid, .7, .3)
			res := b.Reserve(p, []int{1, 2}, "u", false, s, instant)
			require.NotNil(t, res)
			require.True(t, res.Normal)
			require.Equal(t, 1, b.Pending())
			changed := testPlan(Rapid, .7, .3)
			l := &changed.Lanes[res.ID-1]
			switch cause {
			case "new_route":
				changed.Version++
			case "rotated_credential":
				l.Revision = "next"
			case "expired":
				changed.ValidUntil = instant.Unix()
			case "no_target":
				l.Share = 0
			case "role_changed":
				l.Role = "reserve"
			case "new_loss":
				l.Cost = ptr(int64(300000))
			}
			_, ok := b.Commit(res, changed, res.ID, Rapid, "u", false, s, instant)
			require.False(t, ok)
			b.Cancel(res)
			b.Cancel(res)
			require.Zero(t, b.Pending())
			// A rollback of a failed reservation must restore the exact same deficit.
			retry := b.Reserve(p, []int{1, 2}, "u", false, s, instant.Add(time.Millisecond))
			require.Equal(t, res.ID, retry.ID)
			_, ok = b.Commit(retry, p, retry.ID, Rapid, "u", false, s, instant.Add(time.Millisecond))
			require.True(t, ok)
			b.Cancel(retry)
			require.Zero(t, b.Pending())
			next := b.Reserve(p, []int{1, 2}, "u", false, s, instant.Add(2*time.Millisecond))
			require.NotEqual(t, retry.ID, next.ID)
			b.Cancel(next)
		})
	}
}
