package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	LiveScoringAPIQuery string = "TYPE=liveScoring"
	ScheduleAPIQuery    string = "TYPE=schedule"
)

// OneOrMany decodes an MFL list field. MFL's JSON export collapses a
// single-element list into a bare object, so a field can arrive as either
// [{...}, {...}] or {...}.
type OneOrMany[T any] []T

func (o *OneOrMany[T]) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '[' {
		var many []T
		if err := json.Unmarshal(data, &many); err != nil {
			return err
		}
		*o = many
		return nil
	}
	if bytes.Equal(data, []byte("null")) {
		*o = nil
		return nil
	}
	var one T
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	*o = []T{one}
	return nil
}

type LiveScoringResponse struct {
	LiveScoring LiveScoring `json:"liveScoring"`
	Error       *MflError   `json:"error,omitempty"`
}

type LiveScoring struct {
	Week    string                 `json:"week"`
	Matchup OneOrMany[LiveMatchup] `json:"matchup"`
}

type LiveMatchup struct {
	Franchise OneOrMany[LiveFranchise] `json:"franchise"`
}

type LiveFranchise struct {
	ID                      string `json:"id"`
	Score                   string `json:"score"`
	PlayersCurrentlyPlaying string `json:"playersCurrentlyPlaying"`
}

type ScheduleResponse struct {
	Schedule Schedule  `json:"schedule"`
	Error    *MflError `json:"error,omitempty"`
}

type Schedule struct {
	WeeklySchedule OneOrMany[ScheduleWeek] `json:"weeklySchedule"`
}

type ScheduleWeek struct {
	Week    string                     `json:"week"`
	Matchup OneOrMany[ScheduleMatchup] `json:"matchup"`
}

type ScheduleMatchup struct {
	Franchise OneOrMany[ScheduleFranchise] `json:"franchise"`
}

type ScheduleFranchise struct {
	ID string `json:"id"`
	// Score is present only once a week's results are final.
	Score *string `json:"score,omitempty"`
}

// LiveWeek is the scoring table with the in-progress week's scores included.
type LiveWeek struct {
	Week      int         `json:"week"`
	Franchise []Franchise `json:"franchise"`
}

// ScoringResponse is the JSON body served to the web page. Live is omitted
// when no week is in progress; the standings are then the whole story.
type ScoringResponse struct {
	Franchises
	Live *LiveWeek `json:"live,omitempty"`
}

func fetchMflJSON(client HTTPClient, url string, out interface{ mflError() *MflError }) error {
	ctx, cancel := context.WithTimeout(context.Background(), mflAPITimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return err
	}
	if mflErr := out.mflError(); mflErr != nil {
		return fmt.Errorf("MFL API returned error: %w", mflErr)
	}
	return nil
}

func (r *LiveScoringResponse) mflError() *MflError { return r.Error }
func (r *ScheduleResponse) mflError() *MflError    { return r.Error }

func getLiveScoring(client HTTPClient, url string) (LiveScoringResponse, error) {
	var r LiveScoringResponse
	err := fetchMflJSON(client, url, &r)
	return r, err
}

func getSchedule(client HTTPClient, url string) (ScheduleResponse, error) {
	var r ScheduleResponse
	err := fetchMflJSON(client, url, &r)
	return r, err
}

// lastFinalWeek returns the latest week whose results MFL has finalized,
// which is also the latest week reflected in the standings.
func lastFinalWeek(schedule Schedule) int {
	last := 0
	for _, week := range schedule.WeeklySchedule {
		n, err := strconv.Atoi(week.Week)
		if err != nil || n <= last {
			continue
		}
		for _, matchup := range week.Matchup {
			for _, franchise := range matchup.Franchise {
				if franchise.Score != nil {
					last = n
				}
			}
		}
	}
	return last
}

// liveWeekInProgress reports whether the live scoring week has started and
// is not yet reflected in the standings. Between weeks (after results are
// final and before the next week's first kickoff) it returns false.
// lastRegularSeasonWeek of 0 means unknown, in which case it is not enforced.
func liveWeekInProgress(live LiveScoring, finalWeek, lastRegularSeasonWeek int) (int, bool) {
	week, err := strconv.Atoi(live.Week)
	if err != nil || week <= finalWeek {
		return 0, false
	}
	if lastRegularSeasonWeek > 0 && week > lastRegularSeasonWeek {
		return 0, false
	}
	for _, matchup := range live.Matchup {
		for _, franchise := range matchup.Franchise {
			score, _ := strconv.ParseFloat(franchise.Score, 64)
			playing, _ := strconv.Atoi(franchise.PlayersCurrentlyPlaying)
			if score != 0 || playing > 0 {
				return week, true
			}
		}
	}
	return 0, false
}

type result int

const (
	loss result = iota
	tie
	win
)

func compareScores(a, b float64) result {
	switch {
	case a > b:
		return win
	case a < b:
		return loss
	default:
		return tie
	}
}

// applyLiveWeek returns a re-scored copy of standings with the live week's
// scores added: fantasy points once per team, a head-to-head result per
// matchup (the team currently ahead wins), and an AllPlay result against
// every other team. standings is not modified.
func applyLiveWeek(standings Franchises, matchups []LiveMatchup) (Franchises, error) {
	live := Franchises{Franchise: make([]Franchise, len(standings.Franchise))}
	copy(live.Franchise, standings.Franchise)

	byID := make(map[string]*Franchise, len(live.Franchise))
	for i := range live.Franchise {
		byID[live.Franchise[i].TeamID] = &live.Franchise[i]
	}

	// A team plays twice in a double-header week but scores once.
	scores := make(map[string]float64, len(live.Franchise))
	var order []string
	for _, matchup := range matchups {
		for _, lf := range matchup.Franchise {
			if _, seen := scores[lf.ID]; seen {
				continue
			}
			if _, known := byID[lf.ID]; !known {
				continue
			}
			score, err := strconv.ParseFloat(lf.Score, 64)
			if err != nil {
				return Franchises{}, fmt.Errorf("live score for team %s: %w", lf.ID, err)
			}
			scores[lf.ID] = score
			order = append(order, lf.ID)
		}
	}

	for id, score := range scores {
		f := byID[id]
		f.PointsFor = roundFloat(f.PointsFor+score, 2)
		f.PointsForString = strconv.FormatFloat(f.PointsFor, 'f', -1, 64)
	}

	for _, matchup := range matchups {
		if len(matchup.Franchise) != 2 {
			continue
		}
		a, b := matchup.Franchise[0].ID, matchup.Franchise[1].ID
		if _, ok := scores[a]; !ok {
			continue
		}
		if _, ok := scores[b]; !ok {
			continue
		}
		addRecordResult(byID[a], compareScores(scores[a], scores[b]))
		addRecordResult(byID[b], compareScores(scores[b], scores[a]))
	}

	for _, id := range order {
		f := byID[id]
		for _, other := range order {
			if other != id {
				addAllPlayResult(f, compareScores(scores[id], scores[other]))
			}
		}
		f.AllPlayPercentage, f.AllPlayPercentageString = allPlayPercentage(f.AllPlayWins, f.AllPlayLosses, f.AllPlayTies)
	}

	return scoreFranchises(live), nil
}

func addRecordResult(f *Franchise, r result) {
	switch r {
	case win:
		f.RecordWins++
	case loss:
		f.RecordLosses++
	case tie:
		f.RecordTies++
	}
	f.RecordWinsString = strconv.Itoa(f.RecordWins)
	f.RecordLossesString = strconv.Itoa(f.RecordLosses)
	f.RecordTiesString = strconv.Itoa(f.RecordTies)
}

func addAllPlayResult(f *Franchise, r result) {
	switch r {
	case win:
		f.AllPlayWins++
	case loss:
		f.AllPlayLosses++
	case tie:
		f.AllPlayTies++
	}
}

// allPlayPercentage matches MFL's format: three decimals, no leading zero
// (".687"), with ties counting as half a win.
func allPlayPercentage(wins, losses, ties int) (float64, string) {
	games := wins + losses + ties
	if games == 0 {
		return 0, ".000"
	}
	pct := (float64(wins) + 0.5*float64(ties)) / float64(games)
	s := strconv.FormatFloat(pct, 'f', 3, 64)
	if s[0] == '0' {
		s = s[1:]
	}
	return pct, s
}

// buildLiveWeek fetches nothing; it decides from already-fetched data whether
// a live week applies and, if so, scores it. Failures are logged and yield
// nil so the standings still render.
func buildLiveWeek(standings Franchises, live LiveScoringResponse, liveErr error,
	schedule ScheduleResponse, scheduleErr error, lastRegularSeasonWeek int, logf func(string, ...any)) *LiveWeek {
	if liveErr != nil || scheduleErr != nil {
		logf("live week skipped: liveScoring err=%v, schedule err=%v", liveErr, scheduleErr)
		return nil
	}
	week, ok := liveWeekInProgress(live.LiveScoring, lastFinalWeek(schedule.Schedule), lastRegularSeasonWeek)
	if !ok {
		return nil
	}
	scored, err := applyLiveWeek(standings, live.LiveScoring.Matchup)
	if err != nil {
		logf("live week skipped: %v", err)
		return nil
	}
	return &LiveWeek{Week: week, Franchise: scored.Franchise}
}

const mflAPITimeout = 2 * time.Second
