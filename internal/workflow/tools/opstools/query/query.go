// Package query runs jq-like expressions over JSON and YAML on the harness side for ops sessions.
package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/itchyny/gojq"
	yaml "go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const Name = "ops_query"

const (
	formatAuto  = "auto"
	formatJSON  = "json"
	formatYAML  = "yaml"
	decimalBase = 10
	bitSize     = 64
	minMaxLines = 10
)

var description = prompt.New("tools/opstools/query/description", "Run a jq expression over JSON or single or multi-document YAML on the harness side, so the target needs no jq or yq. "+
	"Give exactly one source: input text, a file path on a target, or a read-only command on a target whose output is queried. "+
	"Without slurp the query runs once per document; with slurp all documents form one array. Raw prints strings without quotes. Output is JSON by default or YAML when output is yaml; pretty indents JSON output.")

var querySpec = adapter.Register(adapter.ToolSpec{
	Name:          Name,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Query JSON or YAML",
	Description:   description.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{` +
		`"query":{"type":"string","description":"jq expression, such as .items[].metadata.name"},` +
		`"format":{"type":"string","enum":["auto","json","yaml"],"description":"Input format; default auto"},` +
		`"output":{"type":"string","enum":["json","yaml"],"description":"Output format; default json"},` +
		`"input":{"type":"string","description":"JSON or YAML text to query"},` +
		target.DefaultSchema + `,` +
		`"path":{"type":"string","description":"File on the target to read"},` +
		`"command":{"type":"string","description":"Read-only command on the target whose output is queried"},` +
		`"raw":{"type":"boolean","description":"Print strings without quotes"},` +
		`"pretty":{"type":"boolean","description":"Indent JSON output"},` +
		`"slurp":{"type":"boolean","description":"Read all documents as one array"},` +
		`"max_lines":{"type":"integer","minimum":` + strconv.Itoa(minMaxLines) + `,"maximum":` + strconv.Itoa(toolkit.MaxLinesCeiling) + `,"description":"Output lines kept, default ` + strconv.Itoa(toolkit.DefaultMaxLines) + `"}}}`),
})

func Tool(runner target.Runner) toolkit.Tool {
	return toolkit.Tool{
		Spec: querySpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Query    string `json:"query"`
				Format   string `json:"format"`
				Output   string `json:"output"`
				Input    string `json:"input"`
				Target   string `json:"target"`
				Path     string `json:"path"`
				Command  string `json:"command"`
				Raw      bool   `json:"raw"`
				Pretty   bool   `json:"pretty"`
				Slurp    bool   `json:"slurp"`
				MaxLines int    `json:"max_lines"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if strings.TrimSpace(args.Query) == "" {
				return toolkit.Fail("query is empty"), nil
			}
			hasInput := strings.TrimSpace(args.Input) != ""
			hasPath := strings.TrimSpace(args.Path) != ""
			hasCommand := strings.TrimSpace(args.Command) != ""
			sources := 0
			for _, set := range []bool{hasInput, hasPath, hasCommand} {
				if set {
					sources++
				}
			}
			if sources != 1 {
				return toolkit.Fail("give exactly one of input, path or command"), nil
			}
			format := args.Format
			if format == "" {
				format = formatAuto
			}
			if format != formatAuto && format != formatJSON && format != formatYAML {
				return toolkit.Fail("format must be auto, json or yaml"), nil
			}
			output := args.Output
			if output == "" {
				output = formatJSON
			}
			if output != formatJSON && output != formatYAML {
				return toolkit.Fail("output must be json or yaml"), nil
			}
			options := outputOptions{format: output, raw: args.Raw, pretty: args.Pretty}
			parsed, err := gojq.Parse(args.Query)
			if err != nil {
				return toolkit.Fail("invalid query: %v", err), nil
			}
			var intro, text string
			if hasInput {
				text = args.Input
			} else {
				name := args.Target
				if strings.TrimSpace(name) == "" {
					name = "local"
				}
				text, intro, err = runner.ReadSource(ctx, name, args.Path, args.Command)
				if err != nil {
					if ctx.Err() != nil {
						return adapter.ToolResult{}, ctx.Err()
					}
					return toolkit.Fail("%s%v", intro, err), nil
				}
			}
			values, err := decodeDocuments(text, format)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			if len(values) == 0 {
				return toolkit.Fail("%sno JSON or YAML documents to query", intro), nil
			}
			inputs := values
			if args.Slurp {
				inputs = []any{values}
			}
			var out []string
			for _, input := range inputs {
				produced, err := runQuery(ctx, parsed, input)
				if err != nil {
					if ctx.Err() != nil {
						return adapter.ToolResult{}, ctx.Err()
					}
					return toolkit.Fail("%s%v", intro, err), nil
				}
				for _, value := range produced {
					line, err := formatResult(value, options)
					if err != nil {
						return toolkit.Fail("%s%v", intro, err), nil
					}
					out = append(out, line)
				}
			}
			separator := "\n"
			if output == formatYAML && !args.Raw {
				separator = "\n---\n"
			}
			resultText := strings.Join(out, separator)
			if resultText == "" {
				resultText = "no output"
			}
			return adapter.ToolResult{Text: intro + toolkit.Compact(resultText, args.MaxLines)}, nil
		},
	}
}

func runQuery(ctx context.Context, parsed *gojq.Query, input any) ([]any, error) {
	var values []any
	iter := parsed.RunWithContext(ctx, input)
	for {
		value, ok := iter.Next()
		if !ok {
			break
		}
		if err, ok := value.(error); ok {
			return nil, fmt.Errorf("query: %w", err)
		}
		values = append(values, value)
	}
	return values, nil
}

type outputOptions struct {
	format string
	raw    bool
	pretty bool
}

func formatResult(value any, options outputOptions) (string, error) {
	if options.raw {
		if text, ok := value.(string); ok {
			return text, nil
		}
	}
	if options.format == formatYAML {
		encoded, err := yaml.Marshal(yamlValue(value))
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(string(encoded), "\n"), nil
	}
	encoded, err := gojq.Marshal(value)
	if err != nil {
		return "", err
	}
	if !options.pretty {
		return string(encoded), nil
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, encoded, "", "  "); err != nil {
		return "", err
	}
	return indented.String(), nil
}

func yamlValue(value any) any {
	switch v := value.(type) {
	case *big.Int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: v.String()}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = yamlValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = yamlValue(item)
		}
		return out
	default:
		return v
	}
}

func decodeDocuments(text, format string) ([]any, error) {
	if format == formatAuto && detectFormat(text) == formatJSON {
		values, jsonErr := decodeJSON(text)
		if jsonErr == nil {
			return values, nil
		}
		yamlValues, yamlErr := decodeYAML(text)
		if yamlErr == nil {
			return yamlValues, nil
		}
		return nil, jsonErr
	}
	if format == formatJSON {
		return decodeJSON(text)
	}
	return decodeYAML(text)
}

func detectFormat(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return formatJSON
	}
	return formatYAML
}

func decodeJSON(text string) ([]any, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var values []any
	for {
		var value any
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		values = append(values, normalize(value))
	}
	return values, nil
}

func decodeYAML(text string) ([]any, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var values []any
	for {
		var value any
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
		if value == nil {
			continue
		}
		values = append(values, normalize(value))
	}
	return values, nil
}

func normalize(value any) any {
	switch v := value.(type) {
	case nil, bool, string:
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalize(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			name, ok := key.(string)
			if !ok {
				name = fmt.Sprint(key)
			}
			out[name] = normalize(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalize(item)
		}
		return out
	case json.Number:
		if n, err := strconv.ParseInt(string(v), decimalBase, bitSize); err == nil {
			if int64(int(n)) == n {
				return int(n)
			}
			return big.NewInt(n)
		}
		if bi, ok := new(big.Int).SetString(string(v), decimalBase); ok {
			return bi
		}
		if f, err := strconv.ParseFloat(string(v), bitSize); err == nil {
			return f
		}
		return string(v)
	case int:
		return v
	case int8:
		return int(v)
	case int16:
		return int(v)
	case int32:
		return int(v)
	case int64:
		if int64(int(v)) == v {
			return int(v)
		}
		return big.NewInt(v)
	case uint:
		if uint64(v) <= uint64(math.MaxInt) {
			return int(v)
		}
		return new(big.Int).SetUint64(uint64(v))
	case uint8:
		return int(v)
	case uint16:
		return int(v)
	case uint32:
		return int(v)
	case uint64:
		if v <= uint64(math.MaxInt) {
			return int(v)
		}
		return new(big.Int).SetUint64(v)
	case *big.Int:
		return v
	case float32:
		return float64(v)
	case float64:
		return v
	case time.Time:
		return v.Format(time.RFC3339)
	default:
		return fmt.Sprint(v)
	}
}
