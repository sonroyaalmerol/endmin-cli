package views

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

var iconPatterns = []*regexp.Regexp{
	regexp.MustCompile(`material-symbols-outlined[^>]*>([a-z0-9_]+)<`),
	regexp.MustCompile(`EmptyState\("([a-z0-9_]+)"`),
	regexp.MustCompile(`Icon:\s*"([a-z0-9_]+)"`),
}

var iconFuncPattern = regexp.MustCompile(`(?s)func [A-Za-z]*Icon\([^)]*\) string \{(.*?)\n\}`)
var iconReturnPattern = regexp.MustCompile(`return "([a-z0-9_]+)"`)
var textContentPattern = regexp.MustCompile(`textContent\s*=\s*([^;]*)`)
var jsStringPattern = regexp.MustCompile(`['"]([a-z0-9_]+)['"]`)

var woff2KnownTags = []string{
	"cmap", "head", "hhea", "hmtx", "maxp", "name", "OS/2", "post",
	"cvt ", "fpgm", "glyf", "loca", "prep", "CFF ", "VORG", "EBDT",
	"EBLC", "gasp", "hdmx", "kern", "LTSH", "PCLT", "VDMX", "vhea",
	"vmtx", "BASE", "GDEF", "GPOS", "GSUB", "EBSC", "JSTF", "MATH",
	"CBDT", "CBLC", "COLR", "CPAL", "SVG ", "sbix", "acnt", "avar",
	"bdat", "bloc", "bsln", "cvar", "fdsc", "feat", "fmtx", "fvar",
	"gvar", "hsty", "just", "lcar", "mort", "morx", "opbd", "prop",
	"trak", "Zapf", "Silf", "Glat", "Gloc", "Feat", "Sill",
}

func TestMaterialIconsExistInFontSubset(t *testing.T) {
	font := loadFontLigatures(t, filepath.Join("..", "static", "fonts", "material-symbols-outlined.woff2"))
	if !font["folder"] {
		t.Fatal("font parser self-check failed: folder is not a ligature")
	}
	if font["zz_not_an_icon"] {
		t.Fatal("font parser self-check failed: bogus name reported as a ligature")
	}
	manifest, err := os.ReadFile(filepath.Join("..", "static", "fonts", "material-symbols-outlined.txt"))
	if err != nil {
		t.Fatal(err)
	}
	available := map[string]bool{}
	for name := range strings.FieldsSeq(string(manifest)) {
		available[name] = true
	}
	if len(font) < len(available) {
		t.Fatalf("font yields %d ligatures, manifest lists %d", len(font), len(available))
	}
	var drift []string
	for name := range available {
		if !font[name] {
			drift = append(drift, name)
		}
	}
	sort.Strings(drift)
	if len(drift) > 0 {
		t.Fatalf("manifest names are not ligatures in the font: %s", strings.Join(drift, ", "))
	}
	used := discoverIcons(t)
	if len(used) == 0 {
		t.Fatal("no icons discovered")
	}
	var missing []string
	for name, path := range used {
		if !font[name] {
			missing = append(missing, name+" ("+path+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("icons missing from font subset: %s", strings.Join(missing, ", "))
	}
}

func discoverIcons(t *testing.T) map[string]string {
	t.Helper()
	used := map[string]string{}
	err := filepath.WalkDir("..", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "node_modules" {
			return filepath.SkipDir
		}
		if entry.IsDir() || strings.HasSuffix(path, "_templ.go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		isJS := strings.HasSuffix(path, ".js")
		if isJS {
			base := filepath.Base(path)
			if base == "htmx.min.js" || base == "sse.js" || base == "flow.js" {
				return nil
			}
		}
		if !isJS && !strings.HasSuffix(path, ".templ") && !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		for _, pattern := range iconPatterns {
			for _, match := range pattern.FindAllStringSubmatch(text, -1) {
				used[match[1]] = path
			}
		}
		for _, body := range iconFuncPattern.FindAllStringSubmatch(text, -1) {
			for _, match := range iconReturnPattern.FindAllStringSubmatch(body[1], -1) {
				used[match[1]] = path
			}
		}
		if isJS {
			for _, assignment := range textContentPattern.FindAllStringSubmatch(text, -1) {
				for _, literal := range jsStringPattern.FindAllStringSubmatch(assignment[1], -1) {
					used[literal[1]] = path
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return used
}

func loadFontLigatures(t *testing.T, name string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	names, err := fontLigatureNames(data)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return names
}

func fontLigatureNames(data []byte) (map[string]bool, error) {
	tables, err := woff2Tables(data)
	if err != nil {
		return nil, err
	}
	cmapData, ok := tables["cmap"]
	if !ok {
		return nil, fmt.Errorf("missing cmap table")
	}
	gsubData, ok := tables["GSUB"]
	if !ok {
		return nil, fmt.Errorf("missing GSUB table")
	}
	cmap, err := parseCmap(cmapData)
	if err != nil {
		return nil, err
	}
	ligatures, err := parseGSUBLigatures(gsubData)
	if err != nil {
		return nil, err
	}
	glyphRune := invertCmap(cmap)
	names := map[string]bool{}
	for _, sequence := range ligatures {
		runes := make([]rune, 0, len(sequence))
		ok := true
		for _, glyph := range sequence {
			r, found := glyphRune[glyph]
			if !found {
				ok = false
				break
			}
			runes = append(runes, r)
		}
		if !ok {
			continue
		}
		name := string(runes)
		if !isIconName(name) {
			continue
		}
		names[name] = true
	}
	return names, nil
}

func isIconName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func invertCmap(cmap map[rune]uint16) map[uint16]rune {
	glyphRune := map[uint16]rune{}
	for r, glyph := range cmap {
		existing, ok := glyphRune[glyph]
		if !ok {
			glyphRune[glyph] = r
			continue
		}
		if !isIconName(string(existing)) && isIconName(string(r)) {
			glyphRune[glyph] = r
		}
	}
	return glyphRune
}

func woff2Tables(data []byte) (map[string][]byte, error) {
	if len(data) < 48 {
		return nil, fmt.Errorf("truncated woff2 header")
	}
	if string(data[:4]) != "wOF2" {
		return nil, fmt.Errorf("bad woff2 signature")
	}
	numTables := int(binary.BigEndian.Uint16(data[12:]))
	totalCompressedSize := int(binary.BigEndian.Uint32(data[20:]))
	pos := 48
	type tableEntry struct {
		tag             string
		origLength      int
		transformLength int
		transformed     bool
	}
	entries := make([]tableEntry, 0, numTables)
	for i := 0; i < numTables; i++ {
		if pos >= len(data) {
			return nil, fmt.Errorf("truncated table directory")
		}
		flags := data[pos]
		pos++
		transformVersion := flags >> 6
		tagIndex := int(flags & 0x3f)
		var tag string
		if tagIndex == 63 {
			if pos+4 > len(data) {
				return nil, fmt.Errorf("truncated custom tag")
			}
			tag = string(data[pos : pos+4])
			pos += 4
		} else {
			if tagIndex >= len(woff2KnownTags) {
				return nil, fmt.Errorf("unknown tag index %d", tagIndex)
			}
			tag = woff2KnownTags[tagIndex]
		}
		origLength, n, err := readUIntBase128(data[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		transformed := transformVersion != 0
		if tag == "glyf" || tag == "loca" {
			transformed = transformVersion == 0
		}
		transformLength := 0
		if transformed {
			transformLength, n, err = readUIntBase128(data[pos:])
			if err != nil {
				return nil, err
			}
			pos += n
		}
		entries = append(entries, tableEntry{tag: tag, origLength: origLength, transformLength: transformLength, transformed: transformed})
	}
	if pos+totalCompressedSize > len(data) {
		return nil, fmt.Errorf("truncated compressed data")
	}
	raw, err := io.ReadAll(brotli.NewReader(bytes.NewReader(data[pos : pos+totalCompressedSize])))
	if err != nil {
		return nil, err
	}
	tables := map[string][]byte{}
	offset := 0
	for _, entry := range entries {
		length := entry.origLength
		if entry.transformed {
			length = entry.transformLength
		}
		if offset+length > len(raw) {
			return nil, fmt.Errorf("table %s out of bounds", entry.tag)
		}
		tables[entry.tag] = raw[offset : offset+length]
		offset += length
	}
	return tables, nil
}

func readUIntBase128(data []byte) (int, int, error) {
	value := 0
	for i := 0; i < 5; i++ {
		if i >= len(data) {
			return 0, 0, fmt.Errorf("truncated UIntBase128")
		}
		b := data[i]
		if i == 0 && b == 0x80 {
			return 0, 0, fmt.Errorf("UIntBase128 with leading zero")
		}
		if value&0xfe000000 != 0 {
			return 0, 0, fmt.Errorf("UIntBase128 overflow")
		}
		value = value<<7 | int(b&0x7f)
		if b&0x80 == 0 {
			return value, i + 1, nil
		}
	}
	return 0, 0, fmt.Errorf("UIntBase128 too long")
}

func parseCmap(data []byte) (map[rune]uint16, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("truncated cmap")
	}
	numTables := int(binary.BigEndian.Uint16(data[2:]))
	glyphs := map[rune]uint16{}
	offsets := make([]int, 0, numTables)
	for i := 0; i < numTables; i++ {
		record := 4 + i*8
		if record+8 > len(data) {
			return nil, fmt.Errorf("truncated cmap encoding record")
		}
		offset := int(binary.BigEndian.Uint32(data[record+4:]))
		if offset+2 > len(data) {
			return nil, fmt.Errorf("truncated cmap subtable")
		}
		offsets = append(offsets, offset)
	}
	for _, offset := range offsets {
		if binary.BigEndian.Uint16(data[offset:]) == 4 {
			if err := parseCmap4(data[offset:], glyphs); err != nil {
				return nil, err
			}
		}
	}
	for _, offset := range offsets {
		if binary.BigEndian.Uint16(data[offset:]) == 12 {
			if err := parseCmap12(data[offset:], glyphs); err != nil {
				return nil, err
			}
		}
	}
	return glyphs, nil
}

func parseCmap4(data []byte, glyphs map[rune]uint16) error {
	if len(data) < 14 {
		return fmt.Errorf("truncated cmap format 4")
	}
	segCountX2 := int(binary.BigEndian.Uint16(data[6:]))
	endOffset := 14
	startOffset := endOffset + segCountX2 + 2
	deltaOffset := startOffset + segCountX2
	rangeOffset := deltaOffset + segCountX2
	if rangeOffset+segCountX2 > len(data) {
		return fmt.Errorf("truncated cmap format 4 arrays")
	}
	for i := 0; i < segCountX2/2; i++ {
		end := int(binary.BigEndian.Uint16(data[endOffset+i*2:]))
		start := int(binary.BigEndian.Uint16(data[startOffset+i*2:]))
		delta := int16(binary.BigEndian.Uint16(data[deltaOffset+i*2:]))
		rangeOff := int(binary.BigEndian.Uint16(data[rangeOffset+i*2:]))
		if start > end {
			continue
		}
		for c := start; c <= end && c <= 0xffff; c++ {
			if c == 0xffff {
				break
			}
			var glyph uint16
			if rangeOff == 0 {
				glyph = uint16(c + int(delta))
			} else {
				addr := rangeOffset + i*2 + rangeOff + 2*(c-start)
				if addr+2 > len(data) {
					return fmt.Errorf("truncated cmap format 4 glyph array")
				}
				glyph = binary.BigEndian.Uint16(data[addr:])
				if glyph != 0 {
					glyph = uint16(int(glyph) + int(delta))
				}
			}
			if glyph != 0 {
				glyphs[rune(c)] = glyph
			}
		}
	}
	return nil
}

func parseCmap12(data []byte, glyphs map[rune]uint16) error {
	if len(data) < 16 {
		return fmt.Errorf("truncated cmap format 12")
	}
	numGroups := int(binary.BigEndian.Uint32(data[12:]))
	pos := 16
	for i := 0; i < numGroups; i++ {
		if pos+12 > len(data) {
			return fmt.Errorf("truncated cmap format 12 groups")
		}
		start := binary.BigEndian.Uint32(data[pos:])
		end := binary.BigEndian.Uint32(data[pos+4:])
		glyph := binary.BigEndian.Uint16(data[pos+8:])
		pos += 12
		if start > end || end > 0x10ffff {
			continue
		}
		for c := start; c <= end; c++ {
			glyphs[rune(c)] = glyph + uint16(c-start)
		}
	}
	return nil
}

func parseGSUBLigatures(data []byte) ([][]uint16, error) {
	if len(data) < 10 {
		return nil, fmt.Errorf("truncated GSUB header")
	}
	lookupListOffset := int(binary.BigEndian.Uint16(data[8:]))
	if lookupListOffset+2 > len(data) {
		return nil, fmt.Errorf("truncated GSUB lookup list")
	}
	lookupCount := int(binary.BigEndian.Uint16(data[lookupListOffset:]))
	var ligatures [][]uint16
	for i := 0; i < lookupCount; i++ {
		pos := lookupListOffset + 2 + i*2
		if pos+2 > len(data) {
			return nil, fmt.Errorf("truncated GSUB lookup offset")
		}
		lookupOffset := lookupListOffset + int(binary.BigEndian.Uint16(data[pos:]))
		found, err := parseGSUBLookup(data, lookupOffset)
		if err != nil {
			return nil, err
		}
		ligatures = append(ligatures, found...)
	}
	return ligatures, nil
}

func parseGSUBLookup(data []byte, offset int) ([][]uint16, error) {
	if offset+6 > len(data) {
		return nil, fmt.Errorf("truncated GSUB lookup")
	}
	lookupType := int(binary.BigEndian.Uint16(data[offset:]))
	subTableCount := int(binary.BigEndian.Uint16(data[offset+4:]))
	if offset+6+subTableCount*2 > len(data) {
		return nil, fmt.Errorf("truncated GSUB subtable offsets")
	}
	var ligatures [][]uint16
	for i := 0; i < subTableCount; i++ {
		subOffset := offset + int(binary.BigEndian.Uint16(data[offset+6+i*2:]))
		var (
			found [][]uint16
			err   error
		)
		switch lookupType {
		case 4:
			found, err = parseLigatureSubst(data, subOffset)
		case 7:
			found, err = parseExtensionSubst(data, subOffset)
		}
		if err != nil {
			return nil, err
		}
		ligatures = append(ligatures, found...)
	}
	return ligatures, nil
}

func parseExtensionSubst(data []byte, offset int) ([][]uint16, error) {
	if offset+8 > len(data) {
		return nil, fmt.Errorf("truncated GSUB extension subtable")
	}
	if int(binary.BigEndian.Uint16(data[offset+2:])) != 4 {
		return nil, nil
	}
	target := offset + int(binary.BigEndian.Uint32(data[offset+4:]))
	return parseLigatureSubst(data, target)
}

func parseLigatureSubst(data []byte, offset int) ([][]uint16, error) {
	if offset+6 > len(data) {
		return nil, fmt.Errorf("truncated ligature substitution")
	}
	coverageOffset := offset + int(binary.BigEndian.Uint16(data[offset+2:]))
	setCount := int(binary.BigEndian.Uint16(data[offset+4:]))
	coverage, err := parseCoverage(data, coverageOffset)
	if err != nil {
		return nil, err
	}
	var ligatures [][]uint16
	for i := 0; i < setCount; i++ {
		pos := offset + 6 + i*2
		if pos+2 > len(data) {
			return nil, fmt.Errorf("truncated ligature set offsets")
		}
		setOffset := offset + int(binary.BigEndian.Uint16(data[pos:]))
		if setOffset+2 > len(data) {
			return nil, fmt.Errorf("truncated ligature set")
		}
		if i >= len(coverage) {
			return nil, fmt.Errorf("ligature set %d has no coverage entry", i)
		}
		ligatureCount := int(binary.BigEndian.Uint16(data[setOffset:]))
		for j := 0; j < ligatureCount; j++ {
			ligPos := setOffset + 2 + j*2
			if ligPos+2 > len(data) {
				return nil, fmt.Errorf("truncated ligature offsets")
			}
			ligOffset := setOffset + int(binary.BigEndian.Uint16(data[ligPos:]))
			if ligOffset+4 > len(data) {
				return nil, fmt.Errorf("truncated ligature table")
			}
			componentCount := int(binary.BigEndian.Uint16(data[ligOffset+2:]))
			if componentCount < 1 {
				continue
			}
			if ligOffset+4+(componentCount-1)*2 > len(data) {
				return nil, fmt.Errorf("truncated ligature components")
			}
			sequence := make([]uint16, 0, componentCount)
			sequence = append(sequence, coverage[i])
			for k := 0; k < componentCount-1; k++ {
				sequence = append(sequence, binary.BigEndian.Uint16(data[ligOffset+4+k*2:]))
			}
			ligatures = append(ligatures, sequence)
		}
	}
	return ligatures, nil
}

func parseCoverage(data []byte, offset int) ([]uint16, error) {
	if offset+4 > len(data) {
		return nil, fmt.Errorf("truncated coverage table")
	}
	count := int(binary.BigEndian.Uint16(data[offset+2:]))
	switch binary.BigEndian.Uint16(data[offset:]) {
	case 1:
		if offset+4+count*2 > len(data) {
			return nil, fmt.Errorf("truncated coverage format 1")
		}
		glyphs := make([]uint16, count)
		for i := range glyphs {
			glyphs[i] = binary.BigEndian.Uint16(data[offset+4+i*2:])
		}
		return glyphs, nil
	case 2:
		if offset+4+count*6 > len(data) {
			return nil, fmt.Errorf("truncated coverage format 2")
		}
		size := 0
		for i := 0; i < count; i++ {
			start := int(binary.BigEndian.Uint16(data[offset+4+i*6:]))
			end := int(binary.BigEndian.Uint16(data[offset+6+i*6:]))
			startIndex := int(binary.BigEndian.Uint16(data[offset+8+i*6:]))
			if end < start {
				continue
			}
			if startIndex+end-start+1 > size {
				size = startIndex + end - start + 1
			}
		}
		glyphs := make([]uint16, size)
		for i := 0; i < count; i++ {
			start := int(binary.BigEndian.Uint16(data[offset+4+i*6:]))
			end := int(binary.BigEndian.Uint16(data[offset+6+i*6:]))
			startIndex := int(binary.BigEndian.Uint16(data[offset+8+i*6:]))
			if end < start {
				continue
			}
			for glyph := start; glyph <= end; glyph++ {
				glyphs[startIndex+glyph-start] = uint16(glyph)
			}
		}
		return glyphs, nil
	}
	return nil, fmt.Errorf("unsupported coverage format")
}

func TestStoppedRunDurationIsFrozen(t *testing.T) {
	started := time.Now().Add(-10 * time.Minute)
	stopped := started.Add(90 * time.Second)
	status := StatusView{Status: StateFailed, Started: started, Stopped: stopped}
	if got := status.Duration(); got != 90*time.Second {
		t.Fatalf("duration = %v, want 90s", got)
	}
	attrs := DurationAttrs(status.Started, status.StopAt())
	if _, ok := attrs["data-ended"]; !ok {
		t.Fatalf("failed run must render data-ended so the client ticker stops: %v", attrs)
	}
	link := RunLink{Started: started, Stopped: stopped}
	if !link.StopAt().Equal(stopped) {
		t.Fatalf("link stop = %v, want %v", link.StopAt(), stopped)
	}
	running := StatusView{Status: StateRunning, Started: started}
	if _, ok := DurationAttrs(running.Started, running.StopAt())["data-ended"]; ok {
		t.Fatal("running run must keep ticking")
	}
}
