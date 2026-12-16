package rfc

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Erratum is an error reported in an RFC.
type Erratum struct {
	ID        int
	Status    string // Verified, Reported, Held for Document Update or Rejected
	Type      string // Technical or Editorial
	Section   string // as reported, such as "4.1", "GLOBAL" or "Appendix A"
	Original  string
	Corrected string
	Notes     string
	Submitted string
}

// Errata are the errata of every RFC.
type Errata map[int][]Erratum

type rawErratum struct {
	ID        string `json:"errata_id"`
	DocID     string `json:"doc-id"`
	Status    string `json:"errata_status_code"`
	Type      string `json:"errata_type_code"`
	Section   string `json:"section"`
	Original  string `json:"orig_text"`
	Corrected string `json:"correct_text"`
	Notes     string `json:"notes"`
	Submitted string `json:"submit_date"`
}

// ParseErrata reads the RFC Editor's errata.json.
func ParseErrata(r io.Reader) (Errata, error) {
	decoder := json.NewDecoder(r)
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("rfc errata: %w", err)
	}
	out := Errata{}
	for decoder.More() {
		var raw rawErratum
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("rfc errata: %w", err)
		}
		n, ok := Number(raw.DocID)
		if !ok {
			continue
		}
		id, err := strconv.Atoi(raw.ID)
		if err != nil {
			continue
		}
		out[n] = append(out[n], Erratum{
			ID: id, Status: strings.TrimSpace(raw.Status), Type: strings.TrimSpace(raw.Type), Section: strings.TrimSpace(raw.Section),
			Original: strings.TrimRight(raw.Original, " \n"), Corrected: strings.TrimRight(raw.Corrected, " \n"),
			Notes: strings.TrimSpace(raw.Notes), Submitted: raw.Submitted,
		})
	}
	for n := range out {
		slices.SortFunc(out[n], func(a, b Erratum) int { return a.ID - b.ID })
	}
	return out, nil
}

// Standing says whether an erratum still stands: it was not rejected.
func (e *Erratum) Standing() bool { return !strings.EqualFold(e.Status, "Rejected") }

// In says whether the erratum is about section s or one of its subsections.
func (e *Erratum) In(s *Section) bool {
	if s == nil {
		return true
	}
	at := strings.TrimSpace(e.Section)
	for _, prefix := range []string{"section ", "sections ", "sec. ", "appendix ", "§"} {
		if len(at) >= len(prefix) && strings.EqualFold(at[:len(prefix)], prefix) {
			at = strings.TrimSpace(at[len(prefix):])
		}
	}
	// A number may come with its title, as "3.  Values" does.
	if number, _ := split(at); number != "" {
		at = number
	}
	at = strings.ToUpper(strings.TrimRight(at, ". "))
	if s.Number == "" {
		return key(at) == key(s.Title)
	}
	return at == s.Number || strings.HasPrefix(at, s.Number+".")
}
