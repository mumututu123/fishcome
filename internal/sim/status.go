package sim

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DayMS          = 24 * 60 * 60 * 1000
	MealIntervalMS = 60 * 60 * 1000
	FoodLifeMS     = 300000
	WorldStepMS    = 500
	DiagonalSwim   = math.Sqrt2
)

var EyeGlyphs = [6]string{"0", "O", "o", "。", ".", "口"}

func IsEyeGlyph(ch string) bool {
	for _, eye := range EyeGlyphs {
		if ch == eye {
			return true
		}
	}
	return false
}

type PathEvent struct {
	Slot         *int64   `json:"slot,omitempty"`
	At           *int64   `json:"at,omitempty"`
	LegendReason string   `json:"legendReason,omitempty"`
	Arm          *int     `json:"arm,omitempty"`
	Attack       *int     `json:"attack,omitempty"`
	ID           string   `json:"id"`
	T            int64    `json:"t"`
	Reason       string   `json:"reason"`
	Target       string   `json:"target"`
	Rank         int      `json:"rank,omitempty"`
	Birth        string   `json:"birth,omitempty"`
	From         string   `json:"from,omitempty"`
	Before       string   `json:"before,omitempty"`
	After        string   `json:"after,omitempty"`
	Fish         string   `json:"fish,omitempty"`
	Cause        string   `json:"cause,omitempty"`
	Seed         string   `json:"seed,omitempty"`
	X            *float64 `json:"x,omitempty"`
	Y            *float64 `json:"y,omitempty"`
}

type CharCell struct {
	ID         string          `json:"id"`
	Payer      string          `json:"payer"`
	Ch         string          `json:"ch"`
	Color      string          `json:"color"`
	Kind       string          `json:"kind"`
	Entity     string          `json:"entity"`
	X          float64         `json:"x"`
	Y          float64         `json:"y"`
	Born       int64           `json:"-"`
	Fall       float64         `json:"-"`
	HasBorn    bool            `json:"-"`
	HasFall    bool            `json:"-"`
	Created    int64           `json:"created"`
	MoveAt     int64           `json:"moveAt,omitempty"`
	EditAt     int64           `json:"editAt,omitempty"`
	Path       []PathEvent     `json:"path"`
	Wild       *WildCell       `json:"wild,omitempty"`
	SwayFromX  *float64        `json:"swayFromX,omitempty"`
	SwayAt     *int64          `json:"swayAt,omitempty"`
	EcoGraceAt *int64          `json:"ecoGraceAt,omitempty"`
	Plankton   *PlanktonOrigin `json:"plankton,omitempty"`
	Ghost      *GhostOrigin    `json:"ghost,omitempty"`
	Chat       string          `json:"chat,omitempty"`
	ChatIndex  *int            `json:"chatIndex,omitempty"`
}

type charCellJSON CharCell

type charCellRow struct {
	charCellJSON
	Born *int64   `json:"born,omitempty"`
	Fall *float64 `json:"fall,omitempty"`
}

func (c CharCell) MarshalJSON() ([]byte, error) {
	row := charCellRow{charCellJSON: charCellJSON(c)}
	if c.HasBorn || c.Born != 0 || c.Kind == "food" {
		row.Born = &c.Born
	}
	if c.HasFall || c.Fall != 0 || c.Kind == "food" {
		row.Fall = &c.Fall
	}
	return json.Marshal(row)
}

func (c *CharCell) UnmarshalJSON(data []byte) error {
	var row charCellRow
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*c = CharCell(row.charCellJSON)
	if row.Born != nil {
		c.Born, c.HasBorn = *row.Born, true
	}
	if row.Fall != nil {
		c.Fall, c.HasFall = *row.Fall, true
	}
	return nil
}

type FishState struct {
	ID            string   `json:"id"`
	Actor         string   `json:"actor"`
	Nick          string   `json:"nick"`
	Name          string   `json:"name,omitempty"`
	Gender        string   `json:"gender,omitempty"`
	Birth         string   `json:"birth,omitempty"`
	Parents       []string `json:"parents,omitempty"`
	X             float64  `json:"x"`
	Y             float64  `json:"y"`
	Facing        float64  `json:"facing"`
	Created       int64    `json:"created"`
	LastFed       int64    `json:"lastFed"`
	LastMealAt    int64    `json:"-"`
	HasLastMealAt bool     `json:"-"`
	HungerAt      int64    `json:"hungerAt"`
	CX            float64  `json:"cx"`
	CY            float64  `json:"cy"`
	PosAt         int64    `json:"posAt"`
}

// The checkpoint distinguishes no meal from a legitimate timestamp of zero.
type fishStateJSON FishState

func (f FishState) MarshalJSON() ([]byte, error) {
	var last *int64
	if f.HasLastMealAt {
		last = &f.LastMealAt
	}
	return json.Marshal(struct {
		fishStateJSON
		LastMealAt *int64 `json:"lastMealAt,omitempty"`
	}{fishStateJSON(f), last})
}

func (f *FishState) UnmarshalJSON(data []byte) error {
	var row struct {
		fishStateJSON
		LastMealAt *int64 `json:"lastMealAt"`
		LastFed    *int64 `json:"lastFed"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*f = FishState(row.fishStateJSON)
	f.LastFed = f.Created
	if row.LastFed != nil {
		f.LastFed = *row.LastFed
	}
	if row.LastMealAt != nil {
		f.LastMealAt, f.HasLastMealAt = *row.LastMealAt, true
	}
	return nil
}

type SceneState struct {
	ID     string  `json:"id"`
	Actor  string  `json:"actor"`
	Nick   string  `json:"nick"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	PosAt  int64   `json:"posAt"`
	PoseID string  `json:"poseId"`
	Fixed  bool    `json:"fixed,omitempty"`
}

type TravelRecord struct {
	Since int64              `json:"since"`
	Days  map[string]float64 `json:"days"`
}

func LastMealAt(fish FishState, recorded *int64) (int64, bool) {
	var latest int64
	has := false
	if recorded != nil {
		latest, has = *recorded, true
	}
	if fish.HasLastMealAt && (!has || fish.LastMealAt > latest) {
		latest, has = fish.LastMealAt, true
	}
	if fish.LastFed > fish.Created && (!has || fish.LastFed > latest) {
		latest, has = fish.LastFed, true
	}
	return latest, has
}

type FeedStatus struct {
	LastMealAt  int64
	HasLastMeal bool
	NextMealAt  int64
	HasNextMeal bool
	CanEat      bool
}

func FeedingStatus(fish FishState, now int64, recorded *int64) FeedStatus {
	last, has := LastMealAt(fish, recorded)
	if !has {
		return FeedStatus{CanEat: true}
	}
	next := last + MealIntervalMS
	return FeedStatus{last, true, next, true, now >= next}
}

var shanghai = time.FixedZone("UTC+8", 8*60*60)

func ShanghaiDay(nowMS int64) string {
	return time.UnixMilli(nowMS).In(shanghai).Format("2006-01-02")
}

func RecordMovement(travel map[string]*TravelRecord, fishID string, trail int, nowMS int64) {
	if trail == 4 {
		return
	}
	distance := DiagonalSwim
	if trail&1 != 0 {
		distance = 1
	}
	rec := travel[fishID]
	if rec == nil {
		rec = &TravelRecord{Since: nowMS, Days: make(map[string]float64)}
		travel[fishID] = rec
	}
	rec.Days[ShanghaiDay(nowMS)] += distance
}

func ValidTravel(rec TravelRecord) bool {
	if rec.Since < 0 || rec.Days == nil {
		return false
	}
	for day, distance := range rec.Days {
		date, err := time.Parse("2006-01-02", day)
		if err != nil || date.Format("2006-01-02") != day || distance < 0 || math.IsNaN(distance) || math.IsInf(distance, 0) {
			return false
		}
	}
	return true
}

func MergeTravel(left, right *TravelRecord) (*TravelRecord, error) {
	if right == nil || !ValidTravel(*right) {
		return nil, errors.New("鱼运动记录无效")
	}
	merged := &TravelRecord{Since: right.Since, Days: make(map[string]float64)}
	if left != nil {
		merged.Since = min(left.Since, right.Since)
		for day, dist := range left.Days {
			merged.Days[day] = dist
		}
	}
	for day, dist := range right.Days {
		merged.Days[day] = max(merged.Days[day], dist)
	}
	return merged, nil
}

type FishStatus struct {
	FeedStatus
	Day             string
	Movement        float64
	Meals24         int
	Hungry          bool
	HoursSinceFed   float64
	NeverFed        bool
	TrackedSince    int64
	HasTrackedSince bool
	PartialMovement bool
}

// meals is the ascending list of recorded, deduplicated meal times.
func ComputeFishStatus(fish FishState, travel *TravelRecord, meals []int64, now int64) FishStatus {
	upper := func(at int64) int {
		return sort.Search(len(meals), func(i int) bool { return meals[i] > at })
	}
	eaten := upper(now)
	var recorded *int64
	if eaten > 0 {
		recorded = &meals[eaten-1]
	}
	feeding := FeedingStatus(fish, now, recorded)
	status := FishStatus{
		FeedStatus: feeding, Day: ShanghaiDay(now), Meals24: eaten - upper(now-DayMS),
		Hungry: now-fish.LastFed >= DayMS, HoursSinceFed: max(0, float64(now-fish.LastFed)/MealIntervalMS),
		NeverFed: !feeding.HasLastMeal,
	}
	if travel != nil {
		status.Movement = travel.Days[status.Day]
		status.TrackedSince, status.HasTrackedSince = travel.Since, true
		status.PartialMovement = travel.Since > fish.Created
	}
	return status
}

func DefaultFishName(account string, number, size int) string {
	name := []rune(fmt.Sprintf("%s的第%d条鱼", account, number))
	return string(name[:min(len(name), max(0, size))])
}

func FishNameError(name *string, size int) string {
	if name == nil {
		return ""
	}
	// ECMAScript String.trim whitespace, including BOM but not NEL.
	trimmed := strings.Trim(*name, "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff")
	if trimmed == "" || trimmed != *name || strings.ContainsFunc(*name, func(r rune) bool { return r <= 0x1f || r == 0x7f }) {
		return "请输入不含换行的鱼名"
	}
	if utf8.RuneCountInString(*name) > size {
		return fmt.Sprintf("鱼名最多 %d 字，不能超过鱼身鱼元数", size)
	}
	return ""
}
