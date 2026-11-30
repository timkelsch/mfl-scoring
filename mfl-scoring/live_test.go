package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestOneOrManyDecodesObjectOrArray(t *testing.T) {
	var many LiveScoring
	if err := json.Unmarshal([]byte(`{"week":"3","matchup":[{"franchise":[{"id":"1"},{"id":"2"}]},{"franchise":[{"id":"3"},{"id":"4"}]}]}`), &many); err != nil {
		t.Fatal(err)
	}
	if len(many.Matchup) != 2 || len(many.Matchup[1].Franchise) != 2 {
		t.Fatalf("array form: got %+v", many)
	}

	var one LiveScoring
	if err := json.Unmarshal([]byte(`{"week":"3","matchup":{"franchise":[{"id":"1"},{"id":"2"}]}}`), &one); err != nil {
		t.Fatal(err)
	}
	if len(one.Matchup) != 1 || one.Matchup[0].Franchise[1].ID != "2" {
		t.Fatalf("object form: got %+v", one)
	}
}

func TestLastFinalWeek(t *testing.T) {
	var s Schedule
	err := json.Unmarshal([]byte(`{"weeklySchedule":[
		{"week":"1","matchup":[{"franchise":[{"id":"1","score":"100"},{"id":"2","score":"90"}]}]},
		{"week":"2","matchup":[{"franchise":[{"id":"1","score":"80"},{"id":"2","score":"95"}]}]},
		{"week":"3","matchup":[{"franchise":[{"id":"1","spread":"-3"},{"id":"2","spread":"3"}]}]}
	]}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	if got := lastFinalWeek(s); got != 2 {
		t.Errorf("lastFinalWeek = %d, want 2", got)
	}
}

func TestLiveWeekInProgress(t *testing.T) {
	active := OneOrMany[LiveMatchup]{{Franchise: OneOrMany[LiveFranchise]{
		{ID: "1", Score: "12.5", PlayersCurrentlyPlaying: "0"},
		{ID: "2", Score: "0.0", PlayersCurrentlyPlaying: "0"},
	}}}
	kickoff := OneOrMany[LiveMatchup]{{Franchise: OneOrMany[LiveFranchise]{
		{ID: "1", Score: "0.0", PlayersCurrentlyPlaying: "2"},
		{ID: "2", Score: "0.0", PlayersCurrentlyPlaying: "0"},
	}}}
	idle := OneOrMany[LiveMatchup]{{Franchise: OneOrMany[LiveFranchise]{
		{ID: "1", Score: "0.0", PlayersCurrentlyPlaying: "0"},
		{ID: "2", Score: "0.0", PlayersCurrentlyPlaying: "0"},
	}}}

	tests := []struct {
		name      string
		live      LiveScoring
		final     int
		lastReg   int
		wantWeek  int
		wantInPro bool
	}{
		{"scores posted for the next week", LiveScoring{Week: "12", Matchup: active}, 11, 16, 12, true},
		{"players on the field, no points yet", LiveScoring{Week: "12", Matchup: kickoff}, 11, 16, 12, true},
		{"week already final in standings", LiveScoring{Week: "12", Matchup: active}, 12, 16, 0, false},
		{"between weeks, nothing started", LiveScoring{Week: "13", Matchup: idle}, 12, 16, 0, false},
		{"past the regular season", LiveScoring{Week: "17", Matchup: active}, 16, 16, 0, false},
		{"regular season length unknown", LiveScoring{Week: "17", Matchup: active}, 16, 0, 17, true},
		{"unparseable week", LiveScoring{Week: "", Matchup: active}, 11, 16, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			week, ok := liveWeekInProgress(tc.live, tc.final, tc.lastReg)
			if week != tc.wantWeek || ok != tc.wantInPro {
				t.Errorf("got (%d, %v), want (%d, %v)", week, ok, tc.wantWeek, tc.wantInPro)
			}
		})
	}
}

func TestAllPlayPercentageMatchesMflFormat(t *testing.T) {
	tests := []struct {
		w, l, ti int
		want     string
	}{
		{68, 31, 0, ".687"},
		{58, 40, 1, ".591"},
		{9, 0, 0, "1.000"},
		{0, 0, 0, ".000"},
	}
	for _, tc := range tests {
		if _, got := allPlayPercentage(tc.w, tc.l, tc.ti); got != tc.want {
			t.Errorf("allPlayPercentage(%d,%d,%d) = %q, want %q", tc.w, tc.l, tc.ti, got, tc.want)
		}
	}
}

func liveFixtureStandings() Franchises {
	// Four teams after two weeks. AllPlay is 3 games per week.
	return scoreFranchises(Franchises{Franchise: []Franchise{
		{TeamID: "A", RecordWins: 2, PointsFor: 200, AllPlayWins: 5, AllPlayLosses: 1},
		{TeamID: "B", RecordWins: 1, RecordLosses: 1, PointsFor: 210, AllPlayWins: 4, AllPlayLosses: 2},
		{TeamID: "C", RecordWins: 1, RecordLosses: 1, PointsFor: 180, AllPlayWins: 2, AllPlayLosses: 4},
		{TeamID: "D", RecordLosses: 2, PointsFor: 150, AllPlayWins: 1, AllPlayLosses: 5},
	}})
}

func byTeamID(f Franchises) map[string]Franchise {
	m := make(map[string]Franchise, len(f.Franchise))
	for _, team := range f.Franchise {
		m[team.TeamID] = team
	}
	return m
}

func TestApplyLiveWeek(t *testing.T) {
	standings := liveFixtureStandings()
	before := fmt.Sprintf("%+v", standings)

	// D leads A, B and C are tied.
	matchups := []LiveMatchup{
		{Franchise: OneOrMany[LiveFranchise]{{ID: "A", Score: "80.5"}, {ID: "D", Score: "120"}}},
		{Franchise: OneOrMany[LiveFranchise]{{ID: "B", Score: "100"}, {ID: "C", Score: "100"}}},
	}

	live, err := applyLiveWeek(standings, matchups)
	if err != nil {
		t.Fatal(err)
	}
	if after := fmt.Sprintf("%+v", standings); after != before {
		t.Errorf("standings were modified:\nbefore %s\nafter  %s", before, after)
	}

	got := byTeamID(live)
	checks := []struct {
		id         string
		record     string
		pointsFor  float64
		allPlay    string
		allPlayPct string
	}{
		{"A", "2-1-0", 280.5, "5-4-0", ".556"},
		{"B", "1-1-1", 310, "5-3-1", ".611"},
		{"C", "1-1-1", 280, "3-5-1", ".389"},
		{"D", "1-2-0", 270, "4-5-0", ".444"},
	}
	for _, c := range checks {
		f := got[c.id]
		if f.Record != c.record || f.PointsFor != c.pointsFor || f.AllPlayRecord != c.allPlay ||
			f.AllPlayPercentageString != c.allPlayPct {
			t.Errorf("team %s: got record %s PF %v AllPlay %s %s; want %s %v %s %s", c.id,
				f.Record, f.PointsFor, f.AllPlayRecord, f.AllPlayPercentageString,
				c.record, c.pointsFor, c.allPlay, c.allPlayPct)
		}
	}

	// B: most PF (4) + tied 2nd/3rd record with C... A has best record (4).
	// Record magic: A 2, B 1.5, C 1.5, D 1 -> A 4, B/C 2.5, D 1.
	// PF: B 310 (4), A 280.5 (3), C 280 (2), D 270 (1).
	wantOrder := []string{"A", "B", "C", "D"}
	wantTotal := []float64{7, 6.5, 4.5, 2}
	for i, f := range live.Franchise {
		if f.TeamID != wantOrder[i] || f.TotalScore != wantTotal[i] {
			t.Errorf("position %d: got %s %.1f, want %s %.1f", i, f.TeamID, f.TotalScore, wantOrder[i], wantTotal[i])
		}
	}
}

func TestApplyLiveWeekDoubleHeaderCountsPointsOnce(t *testing.T) {
	standings := liveFixtureStandings()
	matchups := []LiveMatchup{
		{Franchise: OneOrMany[LiveFranchise]{{ID: "A", Score: "100"}, {ID: "B", Score: "90"}}},
		{Franchise: OneOrMany[LiveFranchise]{{ID: "A", Score: "100"}, {ID: "C", Score: "110"}}},
		{Franchise: OneOrMany[LiveFranchise]{{ID: "D", Score: "50"}, {ID: "B", Score: "90"}}},
	}

	live, err := applyLiveWeek(standings, matchups)
	if err != nil {
		t.Fatal(err)
	}
	a := byTeamID(live)["A"]
	if a.PointsFor != 300 {
		t.Errorf("A PointsFor = %v, want 300 (score added once)", a.PointsFor)
	}
	if a.Record != "3-1-0" {
		t.Errorf("A Record = %s, want 3-1-0 (one result per matchup)", a.Record)
	}
	if a.AllPlayRecord != "7-2-0" {
		t.Errorf("A AllPlay = %s, want 7-2-0 (one comparison per other team)", a.AllPlayRecord)
	}
}

func TestApplyLiveWeekRejectsBadScore(t *testing.T) {
	matchups := []LiveMatchup{
		{Franchise: OneOrMany[LiveFranchise]{{ID: "A", Score: "n/a"}, {ID: "B", Score: "1"}}},
	}
	if _, err := applyLiveWeek(liveFixtureStandings(), matchups); err == nil {
		t.Error("expected an error for an unparseable score")
	}
}

func TestBuildLiveWeekOmitsLiveOnFetchError(t *testing.T) {
	got := buildLiveWeek(liveFixtureStandings(), LiveScoringResponse{}, fmt.Errorf("boom"),
		ScheduleResponse{}, nil, 16, t.Logf)
	if got != nil {
		t.Errorf("expected nil live week, got %+v", got)
	}
}

func TestSortFranchisesAppliesTiebreakersForLargeLeagues(t *testing.T) {
	// More than 12 teams so the sort cannot fall back to insertion sort.
	var teams Franchises
	for i := 0; i < 20; i++ {
		teams.Franchise = append(teams.Franchise, Franchise{
			TeamID:            fmt.Sprint(i),
			TotalScore:        float64(i % 3),
			PointsFor:         float64(i % 5),
			AllPlayPercentage: float64(i) / 100,
		})
	}
	sorted := sortFranchises(teams).Franchise
	for i := 1; i < len(sorted); i++ {
		a, b := sorted[i-1], sorted[i]
		ordered := a.TotalScore > b.TotalScore ||
			(a.TotalScore == b.TotalScore && a.PointsFor > b.PointsFor) ||
			(a.TotalScore == b.TotalScore && a.PointsFor == b.PointsFor && a.AllPlayPercentage >= b.AllPlayPercentage)
		if !ordered {
			t.Fatalf("out of order at %d: %+v before %+v", i, a, b)
		}
	}
}
