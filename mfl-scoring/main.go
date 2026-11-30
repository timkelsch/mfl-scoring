package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-secretsmanager-caching-go/secretcache"
	"github.com/gocolly/colly"
	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/jedib0t/go-pretty/v6/text"
)

type LeagueResponse struct {
	Version  string    `json:"version"`
	League   League    `json:"league"`
	Encoding string    `json:"encoding"`
	Error    *MflError `json:"error,omitempty"`
}

// MflError is the error object MFL returns (with HTTP 200) in place of data,
// e.g. {"error":{"$t":"API Key Validation Failed"}} when the API key is not
// valid for the requested season. API keys are minted per league-year.
type MflError struct {
	Text string `json:"$t"`
}

func (e *MflError) Error() string {
	return e.Text
}

type League struct {
	Franchises Franchises `json:"franchises"`
	ID         string     `json:"id"`
	History    History    `json:"history"`
	Name       string     `json:"name"`
	H2H        string     `json:"h2h"`
	BaseURL    string     `json:"baseURL"`

	LastRegularSeasonWeek string `json:"lastRegularSeasonWeek"`
}

type Franchises struct {
	Franchise []Franchise `json:"franchise"`
}

type History struct {
	League []struct {
		URL  string `json:"url"`
		Year string `json:"year"`
	} `json:"league"`
}

type LeagueStandingsResponse struct {
	Version         string          `json:"version"`
	LeagueStandings LeagueStandings `json:"leagueStandings"`
	Encoding        string          `json:"encoding"`
	Error           *MflError       `json:"error,omitempty"`
}

type LeagueStandings struct {
	Franchise []Franchise `json:"franchise"`
}

type Franchise struct {
	TeamID                  string `json:"id"`
	TeamName                string `json:"name"`
	OwnerName               string `json:"owner_name"`
	RecordWins              int
	RecordWinsString        string `json:"h2hw"`
	RecordLosses            int
	RecordLossesString      string `json:"h2hl"`
	RecordTies              int
	RecordTiesString        string `json:"h2ht"`
	Record                  string
	PointsFor               float64
	PointsForString         string `json:"pf"`
	PointScore              float64
	PointScoreString        string
	RecordMagic             float64
	RecordScore             float64
	RecordScoreString       string
	TotalScoreString        string
	TotalScore              float64
	AllPlayWins             int
	AllPlayLosses           int
	AllPlayTies             int
	AllPlayRecord           string
	AllPlayPercentageString string
	AllPlayPercentage       float64
}

const (
	MflURL                  string = "https://www46.myfantasyleague.com/"
	LeagueAPIQuery          string = "TYPE=league"
	LeagueStandingsAPIQuery string = "TYPE=leagueStandings"
	LeagueAPIPath           string = "export?"
	LeagueWebPath           string = "options?"
	PowerRankingsTableQuery string = "O=101"
	LeagueOutputSortQuery   string = "SORT=ALLPLAY"
	LeagueIDQuery           string = "L=15781"
	APIOutputTypeQuery      string = "JSON=1"
)

// SeasonStartMonth is the month the MFL season year rolls over. Before this
// month the app shows the prior season's final results.
const SeasonStartMonth = time.September

// leagueYear returns the MFL season year to query for the given time.
// January through August return the previous calendar year (offseason);
// September onward returns the current calendar year.
func leagueYear(now time.Time) string {
	year := now.Year()
	if now.Month() < SeasonStartMonth {
		year--
	}
	return strconv.Itoa(year)
}

type AllPlayTeamStats struct {
	FranchiseName     string
	AllPlayWins       string
	AllPlayLosses     string
	AllPlayTies       string
	AllPlayPercentage string
}

func main() {
	lambda.Start(handler)
}

// secretCache is created once per Lambda container so the API key is served
// from memory on warm invocations instead of calling Secrets Manager each time.
var getSecretCache = sync.OnceValues(func() (*secretcache.Cache, error) {
	return secretcache.New()
})

func mflExportURL(query, apiKey string) string {
	url := MflURL + leagueYear(time.Now()) + "/" + LeagueAPIPath + query + "&" +
		LeagueIDQuery + "&" + APIOutputTypeQuery
	log.Println(url)
	return url + "&APIKEY=" + apiKey
}

// mflData holds every upstream fetch. All of them run concurrently.
type mflData struct {
	league       LeagueResponse
	leagueErr    error
	standings    LeagueStandingsResponse
	standingsErr error
	live         LiveScoringResponse
	liveErr      error
	schedule     ScheduleResponse
	scheduleErr  error
	allPlay      []AllPlayTeamStats
}

func fetchMflData(apiKey string) mflData {
	var d mflData
	var wg sync.WaitGroup
	client := &http.Client{}
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	run(func() { d.league, d.leagueErr = getFranchiseDetails(client, mflExportURL(LeagueAPIQuery, apiKey)) })
	run(func() {
		d.standings, d.standingsErr = getLeagueStandings(client, mflExportURL(LeagueStandingsAPIQuery, apiKey))
	})
	run(func() { d.live, d.liveErr = getLiveScoring(client, mflExportURL(LiveScoringAPIQuery, apiKey)) })
	run(func() { d.schedule, d.scheduleErr = getSchedule(client, mflExportURL(ScheduleAPIQuery, apiKey)) })
	run(func() { d.allPlay = scrape() })
	wg.Wait()
	return d
}

func handler(request events.APIGatewayProxyRequest) (events.APIGatewayProxyResponse, error) {
	secretCache, err := getSecretCache()
	if err != nil {
		return events.APIGatewayProxyResponse{}, err
	}

	var APIKeySecretID = os.Getenv("API_KEY_SECRET_ID")
	apiKey, err := secretCache.GetSecretString(APIKeySecretID)
	if err != nil {
		return events.APIGatewayProxyResponse{}, err
	}

	data := fetchMflData(apiKey)
	if data.leagueErr != nil {
		return events.APIGatewayProxyResponse{}, data.leagueErr
	}
	if data.standingsErr != nil {
		return events.APIGatewayProxyResponse{}, data.standingsErr
	}

	// Populate the slice of Franchise objects with league standing data
	franchisesWithStandings, err := associateStandingsWithFranchises(data.league, data.standings)
	if err != nil {
		return events.APIGatewayProxyResponse{}, err
	}

	franchisesWithAllPlay, err := appendAllPlay(franchisesWithStandings, data.allPlay)
	if err != nil {
		return events.APIGatewayProxyResponse{}, err
	}

	sortedFranchises := scoreFranchises(franchisesWithAllPlay)

	if outputFormat, exists := request.QueryStringParameters["output"]; exists && outputFormat == "json" {
		lastRegularSeasonWeek, _ := strconv.Atoi(data.league.League.LastRegularSeasonWeek)
		response := ScoringResponse{
			Franchises: sortedFranchises,
			Live: buildLiveWeek(sortedFranchises, data.live, data.liveErr, data.schedule, data.scheduleErr,
				lastRegularSeasonWeek, log.Printf),
		}
		body, err := json.Marshal(response)
		if err != nil {
			return events.APIGatewayProxyResponse{}, err
		}
		return events.APIGatewayProxyResponse{
			Headers: map[string]string{
				"content-type":                "application/json",
				"Access-Control-Allow-Origin": "*",
			},
			Body:       string(body),
			StatusCode: 200,
		}, nil
	}

	if strings.Contains(request.RequestContext.DomainName, "execute-api") {
		return events.APIGatewayProxyResponse{
			Body:       printScoringTableCouthly(sortedFranchises),
			StatusCode: 200,
		}, nil
	}

	return events.APIGatewayProxyResponse{
		Body:       printScoringTableUncouthly(sortedFranchises),
		StatusCode: 200,
	}, nil
}

// scoreFranchises assigns championship points from fantasy points and
// head-to-head record, fills the display strings, and returns the teams in
// final standings order. It reorders franchises in place.
func scoreFranchises(franchises Franchises) Franchises {
	// Assign points to teams based on fantasy points scored, sharing points as necessary when teams tie
	sort.Stable(ByPointsFor{franchises})
	franchises = calculatePointsScore(franchises)

	// Assign points to teams based on head to head record, sharing points as necessary when teams tie
	franchises = calculateRecordMagic(franchises)
	sort.Stable(ByRecordMagic{franchises})
	franchises = calculateRecordScore(franchises)

	franchises = calculateTotalScore(franchises)
	franchises = populateHeadToHeadRecords(franchises)
	franchises = populateAllPlayRecords(franchises)

	return sortFranchises(franchises)
}

// type Franchises struct { []Franchise }

type ByPointsFor struct{ Franchises }
type ByRecordMagic struct{ Franchises }

func (f Franchises) Len() int      { return len(f.Franchise) }
func (f Franchises) Swap(i, j int) { f.Franchise[i], f.Franchise[j] = f.Franchise[j], f.Franchise[i] }

func (f ByPointsFor) Less(i, j int) bool {
	// Sort descending so j < i
	return f.Franchise[j].PointsFor < f.Franchise[i].PointsFor
}

func (f ByRecordMagic) Less(i, j int) bool {
	// Sort descending so j < i
	return f.Franchise[j].RecordMagic < f.Franchise[i].RecordMagic
}

// sortFranchises orders teams by total championship points, then by
// fantasy points, then by AllPlay percentage (the league's tiebreakers).
func sortFranchises(teams Franchises) Franchises {
	sort.SliceStable(teams.Franchise, func(i, j int) bool {
		a, b := teams.Franchise[i], teams.Franchise[j]
		if a.TotalScore != b.TotalScore {
			return a.TotalScore > b.TotalScore
		}
		if a.PointsFor != b.PointsFor {
			return a.PointsFor > b.PointsFor
		}
		return a.AllPlayPercentage > b.AllPlayPercentage
	})

	return teams
}

const (
	TotalPts      string = "Total Pts"
	Record        string = "W-L-T"
	FantasyPts    string = "Fantasy Pts"
	PtsScore      string = "Pts Score"
	RecScore      string = "Rcrd Score"
	AllPlayRecord string = "AllPlay W-L-T"
	AllPlayPct    string = "AllPlay %"
)

func printScoringTableUncouthly(teams Franchises) string {
	t := table.NewWriter()
	t.SetOutputMirror(&bytes.Buffer{})
	t.AppendHeader(table.Row{"Team Name", "Owner", Record, FantasyPts, PtsScore, RecScore, TotalPts,
		AllPlayRecord, AllPlayPct})
	for _, o := range teams.Franchise {
		t.AppendRow([]interface{}{o.TeamName, o.OwnerName, o.Record, o.PointsForString, o.PointScore,
			o.RecordScoreString, o.TotalScoreString, o.AllPlayRecord, o.AllPlayPercentageString})
	}

	columnConfigs := []table.ColumnConfig{
		{Name: Record, Align: text.AlignCenter},
		{Name: FantasyPts, Align: text.AlignCenter},
		{Name: PtsScore, Align: text.AlignCenter},
		{Name: RecScore, Align: text.AlignCenter},
		{Name: TotalPts, Align: text.AlignCenter},
		{Name: AllPlayRecord, Align: text.AlignCenter},
		{Name: AllPlayPct, Align: text.AlignCenter},
	}

	t.SetColumnConfigs(columnConfigs)
	// t.SortBy(sortBy)
	return t.Render()
}

// Hide uncouth team names for professional project.
func printScoringTableCouthly(teams Franchises) string {
	t := table.NewWriter()
	t.SetOutputMirror(&bytes.Buffer{})
	t.AppendHeader(table.Row{"Team ID", Record, FantasyPts, PtsScore, RecScore, TotalPts,
		AllPlayRecord, AllPlayPct})
	for _, o := range teams.Franchise {
		t.AppendRow([]interface{}{o.TeamID, o.Record, o.PointsForString, o.PointScore,
			o.RecordScoreString, o.TotalScoreString, o.AllPlayRecord, o.AllPlayPercentageString})
	}

	columnConfigs := []table.ColumnConfig{
		{Name: Record, Align: text.AlignCenter},
		{Name: FantasyPts, Align: text.AlignCenter},
		{Name: PtsScore, Align: text.AlignCenter},
		{Name: RecScore, Align: text.AlignCenter},
		{Name: TotalPts, Align: text.AlignCenter},
		{Name: AllPlayRecord, Align: text.AlignCenter},
		{Name: AllPlayPct, Align: text.AlignCenter},
	}

	t.SetColumnConfigs(columnConfigs)
	// t.SortBy(sortBy)
	return t.Render() +
		"\n\nTeam names are hidden. There are some weirdos in this league. "
}

func calculateTotalScore(franchises Franchises) Franchises {
	for i := range franchises.Franchise {
		// for i := 0; i < len(franchises); i++ {
		franchises.Franchise[i].TotalScore = franchises.Franchise[i].PointScore + franchises.Franchise[i].RecordScore
		franchises.Franchise[i].TotalScoreString =
			strconv.FormatFloat(franchises.Franchise[i].PointScore+franchises.Franchise[i].RecordScore, 'f', 1, 64)
	}

	return franchises
}

func calculatePointsScore(franchises Franchises) Franchises {
	/* j, err := json.MarshalIndent(franchises, "", "    ")
	if err != nil {
		fmt.Print(err.Error())
	}
	fmt.Println(string(j)) */
	for i := 0; i < len(franchises.Franchise); {
		currentFantasyPoints := franchises.Franchise[i].PointsFor
		var currentPointsForGrabs = float64(len(franchises.Franchise) - i)
		var teamsTied float64 = 1
		for j := i + 1; j < len(franchises.Franchise); j++ {
			if franchises.Franchise[j].PointsFor == currentFantasyPoints {
				currentPointsForGrabs = currentPointsForGrabs + float64(len(franchises.Franchise)) -
					float64(i) - teamsTied
				teamsTied++
			} else {
				break
			}
		}
		var pointsPerTeam = currentPointsForGrabs / teamsTied
		for k := 0; k < int(teamsTied); k++ {
			franchises.Franchise[i+k].PointScore = pointsPerTeam
			franchises.Franchise[i+k].PointScoreString = strconv.FormatFloat(pointsPerTeam, 'f', 1, 64)
		}
		i += int(teamsTied)
	}

	return franchises
}

func calculateRecordMagic(franchises Franchises) Franchises {
	for i := range franchises.Franchise {
		franchises.Franchise[i].RecordMagic = float64(franchises.Franchise[i].RecordWins*1) +
			(float64(franchises.Franchise[i].RecordTies) * 0.5)
	}

	return franchises
}

func calculateRecordScore(franchises Franchises) Franchises {
	for i := 0; i < len(franchises.Franchise); {
		currentMagicPoints := franchises.Franchise[i].RecordMagic
		var currentPointsForGrabs = float64(len(franchises.Franchise) - i)
		var teamsTied float64 = 1
		for j := i + 1; j < len(franchises.Franchise); j++ {
			if franchises.Franchise[j].RecordMagic == currentMagicPoints {
				currentPointsForGrabs = currentPointsForGrabs + float64(len(franchises.Franchise)) -
					float64(i) - teamsTied
				teamsTied++
			} else {
				break
			}
		}
		var pointsPerTeam = currentPointsForGrabs / teamsTied
		for k := 0; k < int(teamsTied); k++ {
			franchises.Franchise[i+k].RecordScore = pointsPerTeam
			franchises.Franchise[i+k].RecordScoreString = strconv.FormatFloat(pointsPerTeam, 'f', 1, 64)
		}
		i += int(teamsTied)
	}

	return franchises
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

func getFranchiseDetails(client HTTPClient, leagueAPIURL string) (LeagueResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), mflAPITimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, leagueAPIURL, http.NoBody)
	if err != nil {
		return LeagueResponse{}, err
	}

	// client := &http.Client{}
	response, err := client.Do(request)
	if err != nil {
		return LeagueResponse{}, err
	}
	defer response.Body.Close()

	responseData, err := io.ReadAll(response.Body)
	if err != nil {
		return LeagueResponse{}, err
	}

	var leagueResponse LeagueResponse
	err = json.Unmarshal(responseData, &leagueResponse)
	if err != nil {
		return LeagueResponse{}, err
	}
	if leagueResponse.Error != nil {
		return LeagueResponse{}, fmt.Errorf("MFL league API returned error for %s: %w", leagueAPIURL, leagueResponse.Error)
	}

	return leagueResponse, nil
}

func getLeagueStandings(client HTTPClient, leagueStandingsAPIURL string) (LeagueStandingsResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), mflAPITimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, leagueStandingsAPIURL, http.NoBody)
	if err != nil {
		return LeagueStandingsResponse{}, err
	}

	// client := &http.Client{}
	response, err := client.Do(request)
	if err != nil {
		return LeagueStandingsResponse{}, err
	}
	defer response.Body.Close()

	responseData, err := io.ReadAll(response.Body)
	if err != nil {
		return LeagueStandingsResponse{}, err
	}

	var leagueStandingsResponse LeagueStandingsResponse
	err = json.Unmarshal(responseData, &leagueStandingsResponse)
	if err != nil {
		return LeagueStandingsResponse{}, err
	}
	if leagueStandingsResponse.Error != nil {
		return LeagueStandingsResponse{}, fmt.Errorf("MFL standings API returned error for %s: %w",
			leagueStandingsAPIURL, leagueStandingsResponse.Error)
	}

	return leagueStandingsResponse, nil
}

func checkResponseParity(leagueResponse LeagueResponse, leagueStandingsResponse LeagueStandingsResponse) error {
	numLeagueFranchises := len(leagueResponse.League.Franchises.Franchise)
	numLeagueStandingsFranchises := len(leagueStandingsResponse.LeagueStandings.Franchise)

	if numLeagueFranchises != numLeagueStandingsFranchises {
		return fmt.Errorf(
			"responses don't have the same number of franchises:\n League API: %d\n LeagueStandings API: %d",
			numLeagueFranchises, numLeagueStandingsFranchises)
	}

	return nil
}

func associateStandingsWithFranchises(franchiseDetailsResponse LeagueResponse,
	leagueStandingsResponse LeagueStandingsResponse) (Franchises, error) {

	err := checkResponseParity(franchiseDetailsResponse, leagueStandingsResponse)
	if err != nil {
		return Franchises{}, err
	}

	franchiseStore := Franchises{
		Franchise: make([]Franchise, len(franchiseDetailsResponse.League.Franchises.Franchise)),
	}

	// Create a map for quick lookup
	standingsMap := make(map[string]Franchise)
	for _, franchise := range leagueStandingsResponse.LeagueStandings.Franchise {
		standingsMap[franchise.TeamID] = franchise
	}

	for i, franchise := range franchiseDetailsResponse.League.Franchises.Franchise {
		franchiseStore.Franchise[i].TeamID = franchise.TeamID
		franchiseStore.Franchise[i].TeamName = franchise.TeamName
		franchiseStore.Franchise[i].OwnerName = franchise.OwnerName

		standing, ok := standingsMap[franchise.TeamID]
		if !ok {
			continue
		}

		franchiseStore.Franchise[i], err = copyStandingsDetails(franchiseStore.Franchise[i], standing)
		if err != nil {
			return franchiseStore, fmt.Errorf("error converting standings details for team %s: %w", franchise.TeamID, err)
		}
	}

	return franchiseStore, nil
}

func copyStandingsDetails(franchise, standing Franchise) (Franchise, error) {
	var err error
	franchise.RecordWinsString = standing.RecordWinsString
	franchise.RecordLossesString = standing.RecordLossesString
	franchise.RecordTiesString = standing.RecordTiesString
	franchise.PointsForString = standing.PointsForString

	franchise.RecordWins, err = convertStringToInteger(standing.RecordWinsString)
	if err != nil {
		return Franchise{}, err
	}
	franchise.RecordLosses, err = convertStringToInteger(standing.RecordLossesString)
	if err != nil {
		return Franchise{}, err
	}
	franchise.RecordTies, err = convertStringToInteger(standing.RecordTiesString)
	if err != nil {
		return Franchise{}, err
	}
	franchise.PointsFor, err = strconv.ParseFloat(standing.PointsForString, 64)
	if err != nil {
		return Franchise{}, err
	}

	return franchise, nil
}

func populateHeadToHeadRecords(franchises Franchises) Franchises {
	for i := 0; i < len(franchises.Franchise); i++ {
		franchises.Franchise[i].Record =
			strconv.Itoa(franchises.Franchise[i].RecordWins) + "-" +
				strconv.Itoa(franchises.Franchise[i].RecordLosses) + "-" +
				strconv.Itoa(franchises.Franchise[i].RecordTies)
	}

	return franchises
}

func convertStringToInteger(str string) (int, error) {
	integer, err := strconv.Atoi(str)
	if err != nil {
		return 0, err
	}

	return integer, nil
}

func roundFloat(val float64, precision uint) float64 {
	ratio := math.Pow(10, float64(precision))
	return math.Round(val*ratio) / ratio
}

const (
	dialerTimeout         = 2 * time.Second
	scrapeTimeout         = 3 * time.Second
	dialerKeepAlive       = 60 * time.Second
	maxIdleConns          = 100
	idleConnTimeout       = 90 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	expectContinueTimeout = 1 * time.Second
)

func newCollector() *colly.Collector {
	c := colly.NewCollector()

	c.WithTransport(&http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   dialerTimeout,
			KeepAlive: dialerKeepAlive,
			DualStack: true,
		}).DialContext,
		MaxIdleConns:          maxIdleConns,
		IdleConnTimeout:       idleConnTimeout,
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		ExpectContinueTimeout: expectContinueTimeout,
	})
	// Stay well inside the Lambda's 5s timeout.
	c.SetRequestTimeout(scrapeTimeout)

	return c
}

func scrape() []AllPlayTeamStats {
	// c := colly.NewCollector(colly.Debugger(&debug.LogDebugger{}))
	c := newCollector()

	var allPlayTeamsStats []AllPlayTeamStats

	c.OnRequest(func(r *colly.Request) {
		log.Println("Scraping: ", r.URL)
	})

	c.OnResponse(func(r *colly.Response) {
		fmt.Println("Status: ", r.StatusCode)
	})

	c.OnHTML("table.report > tbody", func(h *colly.HTMLElement) {
		h.ForEach("tr", func(_ int, el *colly.HTMLElement) {
			allPlayTeamStats := parseRow(el)
			allPlayTeamsStats = append(allPlayTeamsStats, allPlayTeamStats)
		})
	})

	c.OnError(func(r *colly.Response, err error) {
		fmt.Println("Request URL:", r.Request.URL, "failed with response:", r, "\nError:", err)
	})

	err := c.Visit(MflURL + leagueYear(time.Now()) + "/" + LeagueWebPath + LeagueIDQuery +
		"&" + PowerRankingsTableQuery + "&" + LeagueOutputSortQuery)
	if err != nil {
		fmt.Println(err)
	}

	return filterTeams(allPlayTeamsStats)
}

type HTMLElement interface {
	Attr(k string) string
	ChildAttr(goquerySelector, attrName string) string
	ChildText(goquerySelector string) string
	ChildAttrs(goquerySelector, attrName string) []string
	ForEach(goquerySelector string, callback func(int, *colly.HTMLElement))
	ForEachWithBreak(goquerySelector string, callback func(int, *colly.HTMLElement) bool)
	Unmarshal(v interface{}) error
}

func parseRow(h HTMLElement) AllPlayTeamStats {
	// fmt.Printf("%v", h)
	return AllPlayTeamStats{
		FranchiseName:     h.ChildText("td:nth-child(1)"),
		AllPlayWins:       h.ChildText("td:nth-child(13)"),
		AllPlayLosses:     h.ChildText("td:nth-child(14)"),
		AllPlayTies:       h.ChildText("td:nth-child(15)"),
		AllPlayPercentage: h.ChildText("td:nth-child(16)"),
	}
}

func filterTeams(allPlayTeamsStats []AllPlayTeamStats) []AllPlayTeamStats {
	var allPlayTeamsStatsReturn []AllPlayTeamStats

	re := regexp.MustCompile(`^[a-zA-Z]`)

	for _, teamStats := range allPlayTeamsStats {
		if re.MatchString(teamStats.FranchiseName) {
			allPlayTeamsStatsReturn = append(allPlayTeamsStatsReturn, teamStats)
		}
	}

	return allPlayTeamsStatsReturn
}

func appendAllPlay(franchises Franchises, allPlayTeamData []AllPlayTeamStats) (Franchises, error) {
	// Create a map for quick lookup
	allPlayDataMap := make(map[string]AllPlayTeamStats)
	for _, data := range allPlayTeamData {
		allPlayDataMap[data.FranchiseName] = data
	}

	for i, franchise := range franchises.Franchise {
		data, ok := allPlayDataMap[franchise.TeamName]
		if !ok {
			continue
		}

		if err := updateFranchiseWithAllPlayData(&franchises.Franchise[i], data); err != nil {
			return Franchises{}, err
		}
	}

	return franchises, nil
}

func updateFranchiseWithAllPlayData(franchise *Franchise, data AllPlayTeamStats) error {
	var err error

	franchise.AllPlayWins, err = convertStringToInteger(data.AllPlayWins)
	if err != nil {
		return err
	}

	franchise.AllPlayLosses, err = convertStringToInteger(data.AllPlayLosses)
	if err != nil {
		return err
	}

	franchise.AllPlayTies, err = convertStringToInteger(data.AllPlayTies)
	if err != nil {
		return err
	}

	franchise.AllPlayPercentageString = data.AllPlayPercentage

	allPlayPct, err := strconv.ParseFloat(data.AllPlayPercentage, 64)
	if err != nil {
		return err
	}

	franchise.AllPlayPercentage = allPlayPct

	return nil
}

func populateAllPlayRecords(franchises Franchises) Franchises {
	for index := range franchises.Franchise {
		franchises.Franchise[index].AllPlayRecord =
			strconv.Itoa(franchises.Franchise[index].AllPlayWins) + "-" +
				strconv.Itoa(franchises.Franchise[index].AllPlayLosses) + "-" +
				strconv.Itoa(franchises.Franchise[index].AllPlayTies)
	}

	return franchises
}
