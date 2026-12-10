package router

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/atomicfile"
)

var (
	ErrNoHeader = errors.New("csv has no header row")
	ErrNoScores = errors.New("csv has no numeric scores")
)

func ParseCSV(r io.Reader) (map[string]map[string]float64, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, ErrNoHeader
	}
	headers := make([]string, len(records[0]))
	for i, header := range records[0] {
		headers[i] = NormalizeHeader(header)
	}
	models := map[string]map[string]float64{}
	for _, record := range records[1:] {
		if len(record) == 0 {
			continue
		}
		name := strings.TrimSpace(record[0])
		if name == "" {
			continue
		}
		scores := map[string]float64{}
		for i, cell := range record[1:] {
			if i+1 >= len(headers) {
				break
			}
			header := headers[i+1]
			if header == "" {
				continue
			}
			value, err := strconv.ParseFloat(strings.TrimSpace(cell), 64)
			if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				continue
			}
			scores[header] = value
		}
		if len(scores) == 0 {
			continue
		}
		if models[name] == nil {
			models[name] = map[string]float64{}
		}
		maps.Copy(models[name], scores)
	}
	if len(models) == 0 {
		return nil, ErrNoScores
	}
	return models, nil
}

func NormalizeHeader(header string) string {
	header = strings.ToLower(strings.TrimSpace(header))
	header = strings.ReplaceAll(header, " ", "_")
	return strings.ReplaceAll(header, "-", "_")
}

func Percentiles(models map[string]map[string]float64) (p10, p90 map[string]float64) {
	values := map[string][]float64{}
	for _, scores := range models {
		for category, score := range scores {
			if math.IsNaN(score) || math.IsInf(score, 0) {
				continue
			}
			values[category] = append(values[category], score)
		}
	}
	p10, p90 = map[string]float64{}, map[string]float64{}
	for category, scores := range values {
		slices.Sort(scores)
		p10[category] = percentile(scores, 10)
		p90[category] = percentile(scores, 90)
	}
	return p10, p90
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p / 100 * float64(len(sorted)-1)
	low, high := int(math.Floor(pos)), int(math.Ceil(pos))
	if low == high {
		return sorted[low]
	}
	return sorted[low] + (pos-float64(low))*(sorted[high]-sorted[low])
}

func WriteSnapshot(path string, snap Snapshot) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

var (
	ErrNoCategories = errors.New("categories JSON has no groups")
	ErrNoOverlap    = errors.New("no csv column matches a category task")
)

var categoryAliases = map[string]string{
	"if":   "instruction_following",
	"math": "mathematics",
}

func CategoryKey(name string) string {
	key := NormalizeHeader(name)
	if alias, ok := categoryAliases[key]; ok {
		return alias
	}
	return key
}

func ParseCategories(r io.Reader) (map[string][]string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid categories JSON: %w", err)
	}
	groups := make(map[string][]string, len(raw))
	for name, value := range raw {
		if strings.HasPrefix(name, "_") {
			continue
		}
		var tasks []string
		if err := json.Unmarshal(value, &tasks); err != nil {
			return nil, fmt.Errorf("invalid categories JSON: group %q: %w", name, err)
		}
		groups[name] = tasks
	}
	if len(groups) == 0 {
		return nil, ErrNoCategories
	}
	return groups, nil
}

func Aggregate(models map[string]map[string]float64, groups map[string][]string) (map[string]map[string]float64, error) {
	out := make(map[string]map[string]float64, len(models))
	for name, scores := range models {
		row := map[string]float64{}
		for category, tasks := range groups {
			total, count := 0.0, 0
			for _, task := range tasks {
				if value, ok := scores[NormalizeHeader(task)]; ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
					total += value
					count++
				}
			}
			if count > 0 {
				row[CategoryKey(category)] = total / float64(count)
			}
		}
		if len(row) > 0 {
			out[name] = row
		}
	}
	if len(out) == 0 {
		return nil, ErrNoOverlap
	}
	return out, nil
}

var (
	ErrNoSiteScript = errors.New("the LiveBench page links no script")
	ErrNoReleases   = errors.New("the LiveBench script lists no releases")

	siteScriptRe   = regexp.MustCompile(`<script[^>]*\ssrc="([^"]+\.js)"`)
	siteReleasesRe = regexp.MustCompile(`\[("\d{8}"(?:,\s*"\d{8}")*)\]`)
	siteReleaseRe  = regexp.MustCompile(`\d{8}`)
	siteVersionRe  = regexp.MustCompile(`\?v=(\d+)`)
)

func SiteScript(page []byte) (string, error) {
	m := siteScriptRe.FindSubmatch(page)
	if m == nil {
		return "", ErrNoSiteScript
	}
	return string(m[1]), nil
}

func SiteReleases(script []byte) ([]string, string, error) {
	seen := map[string]bool{}
	for _, list := range siteReleasesRe.FindAllSubmatch(script, -1) {
		for _, release := range siteReleaseRe.FindAll(list[1], -1) {
			seen[string(release)] = true
		}
	}
	if len(seen) == 0 {
		return nil, "", ErrNoReleases
	}
	releases := slices.Sorted(maps.Keys(seen))
	slices.Reverse(releases)
	version := ""
	if m := siteVersionRe.FindSubmatch(script); m != nil {
		version = string(m[1])
	}
	return releases, version, nil
}

func ReleaseDate(release string) string {
	if len(release) != 8 {
		return release
	}
	return release[:4] + "-" + release[4:6] + "-" + release[6:]
}

func RenameCategories(models map[string]map[string]float64) map[string]map[string]float64 {
	out := make(map[string]map[string]float64, len(models))
	for name, scores := range models {
		row := make(map[string]float64, len(scores))
		for column, value := range scores {
			row[CategoryKey(column)] = value
		}
		out[name] = row
	}
	return out
}
