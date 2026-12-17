package usage

import (
	"testing"
	"time"
)

func TestResolveTrendGranularity(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 14, 30, 0, 0, loc)

	cases := []struct {
		name   string
		params FilterParams
		since  int64
		until  int64
		want   string
	}{
		{"24h auto", FilterParams{Range: "24h"}, now.Add(-24 * time.Hour).UnixMilli(), now.UnixMilli(), "hour"},
		{"today auto", FilterParams{Range: "today"}, floorToDay(now).UnixMilli(), now.UnixMilli(), "hour"},
		{"yesterday auto", FilterParams{Range: "yesterday"}, floorToDay(now).AddDate(0, 0, -1).UnixMilli(), floorToDay(now).UnixMilli() - 1, "hour"},
		{"7d auto", FilterParams{Range: "7d"}, now.Add(-7 * 24 * time.Hour).UnixMilli(), now.UnixMilli(), "day"},
		{"30d auto", FilterParams{Range: "30d"}, now.Add(-30 * 24 * time.Hour).UnixMilli(), now.UnixMilli(), "day"},
		{"all auto", FilterParams{Range: "all"}, 0, 0, "day"},
		{"custom <=48h auto", FilterParams{Range: "custom"}, now.Add(-36 * time.Hour).UnixMilli(), now.UnixMilli(), "hour"},
		{"custom >48h auto", FilterParams{Range: "custom"}, now.Add(-72 * time.Hour).UnixMilli(), now.UnixMilli(), "day"},
		{"7d override hour", FilterParams{Range: "7d", Granularity: "hour"}, now.Add(-7 * 24 * time.Hour).UnixMilli(), now.UnixMilli(), "hour"},
		{"today override day", FilterParams{Range: "today", Granularity: "day"}, floorToDay(now).UnixMilli(), now.UnixMilli(), "day"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveTrendGranularity(tc.params, tc.since, tc.until, now)
			if got != tc.want {
				t.Fatalf("resolveTrendGranularity(%+v) = %q, want %q", tc.params, got, tc.want)
			}
		})
	}
}

func TestBuildTokenTrendTodayHourlyAndDaily(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 14, 30, 0, 0, loc)
	since := floorToDay(now).UnixMilli()
	until := now.UnixMilli()

	events := []reqEvent{
		{
			TimestampMs:   time.Date(2026, 12, 17, 9, 15, 0, 0, loc).UnixMilli(),
			UncachedInput: 1000,
			CachedInput:   9000,
			Output:        500,
		},
		{
			TimestampMs:   time.Date(2026, 12, 17, 9, 45, 0, 0, loc).UnixMilli(),
			UncachedInput: 2000,
			CachedInput:   8000,
			Output:        500,
		},
		{
			TimestampMs:   time.Date(2026, 12, 17, 11, 5, 0, 0, loc).UnixMilli(),
			UncachedInput: 3000,
			CachedInput:   7000,
			Output:        1000,
		},
	}

	trHour := buildTokenTrend(FilterParams{Range: "today"}, since, until, now, events)
	if trHour.Granularity != "hour" {
		t.Fatalf("granularity = %q, want hour", trHour.Granularity)
	}
	if len(trHour.Buckets) != 24 {
		t.Fatalf("today hourly buckets = %d, want 24", len(trHour.Buckets))
	}
	if trHour.Buckets[9].Label != "09:00" {
		t.Fatalf("bucket[9].Label = %q, want 09:00", trHour.Buckets[9].Label)
	}
	if trHour.Buckets[9].Stats.Total != 21000 || trHour.Buckets[9].Stats.Requests != 2 {
		t.Fatalf("bucket[9] stats = %+v, want total=21000 reqs=2", trHour.Buckets[9].Stats)
	}
	if trHour.Buckets[11].Stats.Total != 11000 {
		t.Fatalf("bucket[11] total = %d, want 11000", trHour.Buckets[11].Stats.Total)
	}
	var sum int64
	for _, b := range trHour.Buckets {
		sum += b.Stats.Total
	}
	if sum != 32000 {
		t.Fatalf("hourly bucket sum = %d, want 32000", sum)
	}

	trDay := buildTokenTrend(FilterParams{Range: "today", Granularity: "day"}, since, until, now, events)
	if trDay.Granularity != "day" {
		t.Fatalf("granularity = %q, want day", trDay.Granularity)
	}
	if len(trDay.Buckets) != 1 || trDay.Buckets[0].Stats.Total != 32000 {
		t.Fatalf("today daily buckets = %+v, want 1 bucket with total=32000", trDay.Buckets)
	}
}

func TestBuildTokenTrendTruncationAndEmpty(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, loc)

	// Empty "all" range returns empty slice, not nil
	trEmpty := buildTokenTrend(FilterParams{Range: "all"}, 0, 0, now, nil)
	if len(trEmpty.Buckets) != 0 {
		t.Fatalf("expected 0 buckets for empty all range, got %d", len(trEmpty.Buckets))
	}

	// >31 days manual hourly truncates to 744 buckets
	since := now.AddDate(0, 0, -45).UnixMilli()
	until := now.UnixMilli()
	trLong := buildTokenTrend(FilterParams{Range: "custom", Granularity: "hour"}, since, until, now, []reqEvent{
		{TimestampMs: now.Add(-2 * time.Hour).UnixMilli(), UncachedInput: 500, Output: 100},
	})
	if !trLong.Truncated || trLong.TruncatedHint == "" {
		t.Fatalf("expected truncation metadata for 45d hourly range, got %+v", trLong)
	}
	if len(trLong.Buckets) != maxHourlyBuckets {
		t.Fatalf("truncated hourly buckets = %d, want %d", len(trLong.Buckets), maxHourlyBuckets)
	}
}

func TestQueryTrendMatchesSummaryTotal(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, loc)

	store := &Store{
		snap: &snapshot{
			threads: map[string]*rawThread{
				"t1": {
					ThreadID:      "t1",
					Title:         "Main Thread",
					WorkspaceRoot: `E:\selfWork\t3-usage-tray`,
					NativeIDs:     []string{"n1"},
				},
			},
			eventsByNative: map[string][]reqEvent{
				"n1": {
					{TimestampMs: now.Add(-3 * time.Hour).UnixMilli(), Model: "m1", UncachedInput: 1000, CachedInput: 4000, Output: 200},
					{TimestampMs: now.Add(-2 * time.Hour).UnixMilli(), Model: "m2", UncachedInput: 500, CachedInput: 1500, Output: 100},
				},
				"u1": {
					{TimestampMs: now.Add(-1 * time.Hour).UnixMilli(), Model: "m1", UncachedInput: 2000, CachedInput: 8000, Output: 300},
				},
			},
			nativeLabel:       map[string]string{"u1": "CLI"},
			parentByChild:     map[string]string{},
			childrenByParent:  map[string][]rawSubagent{},
			sideChatsByParent: map[string][]string{},
		},
	}

	for _, tc := range []FilterParams{
		{Range: "24h", IncludeUnlinked: true},
		{Range: "24h", IncludeUnlinked: false},
		{Range: "24h", Model: "m1", IncludeUnlinked: true},
		{Range: "7d", Granularity: "day", IncludeUnlinked: true},
	} {
		data, err := store.Query(tc, now)
		if err != nil {
			t.Fatalf("Query(%+v) error: %v", tc, err)
		}
		if data.Trend == nil {
			t.Fatalf("Query(%+v) returned nil Trend", tc)
		}
		var sum int64
		for _, b := range data.Trend.Buckets {
			sum += b.Stats.Total
		}
		if sum != data.Summary.Total {
			t.Fatalf("Query(%+v): trend sum %d != summary total %d", tc, sum, data.Summary.Total)
		}
	}
}
