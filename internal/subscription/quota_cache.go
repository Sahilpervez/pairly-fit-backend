package subscription

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache"
)

// quotaKeys builds the Valkey counter key pair for a user on a given UTC day.
// Format: pf:quota:<userID>:<YYYY-MM-DD>:swipes / :superlikes
func quotaKeys(userID uuid.UUID, day time.Time) cache.QuotaKeys {
	d := utcDay(day).Format("2006-01-02")
	base := fmt.Sprintf("pf:quota:%s:%s", userID.String(), d)
	return cache.QuotaKeys{
		Swipes:     base + ":swipes",
		Superlikes: base + ":superlikes",
	}
}

// nextUTCMidnight returns the first instant of the next UTC calendar day after now.
// The result is always in (now, now+24h] — it is safe to use as EXPIREAT.
func nextUTCMidnight(now time.Time) time.Time {
	d := now.UTC()
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}
