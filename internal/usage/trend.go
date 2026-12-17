package usage

import (
	"fmt"
	"strings"
	"time"
)

const maxHourlyBuckets = 31 * 24 // 744 hours (31 days)

// resolveTrendGranularity determines the effective bar-chart granularity ("hour" or "day").
func resolveTrendGranularity(params FilterParams, sinceMs, untilMs int64, now time.Time) string {
	switch strings.ToLower(strings.TrimSpace(params.Granularity)) {
	case "hour":
		return "hour"
	case "day":
		return "day"
	}

	switch strings.ToLower(strings.TrimSpace(params.Range)) {
	case "today", "yesterday", "24h", "":
		return "hour"
	case "7d", "30d", "all":
		return "day"
	case "custom":
		endMs := untilMs
		if endMs <= 0 {
			endMs = now.UnixMilli()
		}
		if sinceMs > 0 && endMs >= sinceMs && endMs-sinceMs <= int64(48*time.Hour/time.Millisecond) {
			return "hour"
		}
		return "day"
	default:
		return "hour"
	}
}

func floorToHour(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
}

func floorToDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func sameLocalDay(a, b time.Time) bool {
	return a.Year() == b.Year() && a.Month() == b.Month() && a.Day() == b.Day()
}

// buildTokenTrend buckets the exact filtered reqEvents into continuous local-time
// hourly or daily buckets so the chart strictly matches DashboardData.Summary.
func buildTokenTrend(params FilterParams, sinceMs, untilMs int64, now time.Time, events []reqEvent) *TokenTrend {
	gran := resolveTrendGranularity(params, sinceMs, untilMs, now)
	loc := now.Location()
	trend := &TokenTrend{
		Granularity: gran,
		Buckets:     []TrendBucket{},
	}

	var minEvMs, maxEvMs int64
	for _, ev := range events {
		if ev.TimestampMs <= 0 {
			continue
		}
		if minEvMs == 0 || ev.TimestampMs < minEvMs {
			minEvMs = ev.TimestampMs
		}
		if ev.TimestampMs > maxEvMs {
			maxEvMs = ev.TimestampMs
		}
	}

	rangeKey := strings.ToLower(strings.TrimSpace(params.Range))

	if gran == "hour" {
		var startHour, endHour time.Time
		switch rangeKey {
		case "today":
			dayStart := floorToDay(now.In(loc))
			startHour = dayStart
			endHour = dayStart.Add(23 * time.Hour)
		case "yesterday":
			dayStart := floorToDay(now.In(loc)).AddDate(0, 0, -1)
			startHour = dayStart
			endHour = dayStart.Add(23 * time.Hour)
		default:
			if sinceMs > 0 {
				startHour = floorToHour(time.UnixMilli(sinceMs).In(loc))
			} else if minEvMs > 0 {
				startHour = floorToHour(time.UnixMilli(minEvMs).In(loc))
			} else {
				return trend
			}
			endMs := untilMs
			if endMs <= 0 {
				endMs = now.UnixMilli()
				if maxEvMs > endMs {
					endMs = maxEvMs
				}
			}
			endHour = floorToHour(time.UnixMilli(endMs).In(loc))
		}

		if endHour.Before(startHour) {
			endHour = startHour
		}

		// Cap extremely wide hourly ranges (>31 days) to avoid thousands of empty buckets.
		totalHours := int(endHour.Sub(startHour)/time.Hour) + 1
		if totalHours > maxHourlyBuckets {
			startHour = endHour.Add(-time.Duration(maxHourlyBuckets-1) * time.Hour)
			trend.Truncated = true
			trend.TruncatedHint = "跨度超过 31 天，按小时仅展示最近 31 天"
		}

		singleDay := sameLocalDay(startHour, endHour)
		indexByStart := make(map[int64]int)
		for cur := startHour; !cur.After(endHour); cur = cur.Add(time.Hour) {
			next := cur.Add(time.Hour)
			label := cur.Format("01/02 15:00")
			if singleDay {
				label = cur.Format("15:00")
			}
			tooltip := fmt.Sprintf("%s ~ %02d:59", cur.Format("01-02 15:00"), cur.Hour())
			startMs := cur.UnixMilli()
			indexByStart[startMs] = len(trend.Buckets)
			trend.Buckets = append(trend.Buckets, TrendBucket{
				StartMs:      startMs,
				EndMs:        next.UnixMilli() - 1,
				Label:        label,
				TooltipTitle: tooltip,
			})
		}

		for _, ev := range events {
			if ev.TimestampMs <= 0 {
				continue
			}
			key := floorToHour(time.UnixMilli(ev.TimestampMs).In(loc)).UnixMilli()
			if idx, ok := indexByStart[key]; ok {
				trend.Buckets[idx].Stats.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
			}
		}
		return trend
	}

	// Daily granularity
	var startDay, endDay time.Time
	switch rangeKey {
	case "today":
		startDay = floorToDay(now.In(loc))
		endDay = startDay
	case "yesterday":
		startDay = floorToDay(now.In(loc)).AddDate(0, 0, -1)
		endDay = startDay
	default:
		if sinceMs > 0 {
			startDay = floorToDay(time.UnixMilli(sinceMs).In(loc))
		} else if minEvMs > 0 {
			startDay = floorToDay(time.UnixMilli(minEvMs).In(loc))
		} else {
			return trend
		}
		endMs := untilMs
		if endMs <= 0 {
			endMs = now.UnixMilli()
			if maxEvMs > endMs {
				endMs = maxEvMs
			}
		}
		endDay = floorToDay(time.UnixMilli(endMs).In(loc))
	}

	if endDay.Before(startDay) {
		endDay = startDay
	}

	indexByStart := make(map[int64]int)
	for cur := startDay; !cur.After(endDay); cur = cur.AddDate(0, 0, 1) {
		next := cur.AddDate(0, 0, 1)
		startMs := cur.UnixMilli()
		indexByStart[startMs] = len(trend.Buckets)
		trend.Buckets = append(trend.Buckets, TrendBucket{
			StartMs:      startMs,
			EndMs:        next.UnixMilli() - 1,
			Label:        cur.Format("01/02"),
			TooltipTitle: cur.Format("2006-01-02"),
		})
	}

	for _, ev := range events {
		if ev.TimestampMs <= 0 {
			continue
		}
		key := floorToDay(time.UnixMilli(ev.TimestampMs).In(loc)).UnixMilli()
		if idx, ok := indexByStart[key]; ok {
			trend.Buckets[idx].Stats.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
		}
	}

	return trend
}
