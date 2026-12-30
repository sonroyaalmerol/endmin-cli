package cold_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
)

type embeddingRequest struct {
	Path, Authorization, ContentType string
	Model                            string   `json:"model"`
	Input                            []string `json:"input"`
}

type embedding struct {
	Index  int       `json:"index"`
	Vector []float32 `json:"embedding"`
}

type embeddingAnswer struct {
	Data []embedding `json:"data"`
}

type embeddingServer struct {
	url   string
	asked []embeddingRequest
}

func serveEmbeddings(t *testing.T, answer func(w http.ResponseWriter, input []string)) *embeddingServer {
	t.Helper()
	s := &embeddingServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked := embeddingRequest{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), ContentType: r.Header.Get("Content-Type")}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("decode the request: %v, expected JSON", err)
		}
		s.asked = append(s.asked, asked)
		answer(w, asked.Input)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func vectorsFor(t *testing.T, vectors map[string][]float32) func(http.ResponseWriter, []string) {
	return func(w http.ResponseWriter, input []string) {
		var answer embeddingAnswer
		for i := len(input) - 1; i >= 0; i-- {
			vector, ok := vectors[input[i]]
			if !ok {
				vector = []float32{0, 1}
			}
			answer.Data = append(answer.Data, embedding{Index: i, Vector: vector})
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("encode the answer: %v", err)
		}
	}
}

func replying(t *testing.T, status int, body string) func(http.ResponseWriter, []string) {
	return func(w http.ResponseWriter, _ []string) {
		w.WriteHeader(status)
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}
}

func newOpenAI(t *testing.T, cfg cold.OpenAIConfig) *cold.OpenAIEmbedder {
	t.Helper()
	e, err := cold.NewOpenAIEmbedder(cfg)
	if err != nil {
		t.Fatalf("new embedder: %v", err)
	}
	return e
}

func TestAnOpenAIEmbedderFusesItsVectorRankWithTheWordRank(t *testing.T) {
	f := recallFixture(t)
	server := serveEmbeddings(t, vectorsFor(t, map[string][]float32{"b": {1, 0}, "v": {0.9, 0.1}, "w": {0, 1}, "zebra": {1, 0}}))
	e := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "small", APIKey: "key"})
	uris := []string{document("both").String(), document("vector").String(), document("words").String()}
	must.OK(t, cold.NewRecall(f.db, f.dir, e).Index(t.Context(), uris, []string{"b", "v", "w"}))

	got := search(t, f, e, "zebra")

	if !slices.Equal(got, []string{"both", "words", "vector"}) {
		t.Fatalf("recalled %v, expected the document in both rankings first and the vector only one last", got)
	}
	first := server.asked[0]
	if first.Authorization != "Bearer key" || first.ContentType != "application/json" || first.Model != "small" {
		t.Fatalf("asked %+v, expected the key, a JSON body and the model", first)
	}
}

func TestAnOpenAIEmbedderWithoutAKeySendsNoAuthorization(t *testing.T) {
	server := serveEmbeddings(t, vectorsFor(t, nil))

	_, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), []string{"a"})

	if err != nil || len(server.asked) != 1 || server.asked[0].Authorization != "" {
		t.Fatalf("asked %+v, %v; expected one request without Authorization for a keyless server", server.asked, err)
	}
}

func TestAnOpenAIEmbedderAsksTheEmbeddingsEndpointOnce(t *testing.T) {
	cases := map[string]string{
		"":                "/embeddings",
		"/":               "/embeddings",
		"/v1":             "/v1/embeddings",
		"/v1/":            "/v1/embeddings",
		"/v1/embeddings":  "/v1/embeddings",
		"/v1/embeddings/": "/v1/embeddings",
	}
	for suffix, want := range cases {
		t.Run(suffix, func(t *testing.T) {
			server := serveEmbeddings(t, vectorsFor(t, nil))

			_, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url + suffix, Model: "m"}).Embed(t.Context(), []string{"a"})

			if err != nil || len(server.asked) != 1 || server.asked[0].Path != want {
				t.Fatalf("base suffix %q asked %+v, %v; expected path %s", suffix, server.asked, err, want)
			}
		})
	}
}

func TestAnOpenAIEmbedderOrdersVectorsByTheirIndex(t *testing.T) {
	server := serveEmbeddings(t, vectorsFor(t, map[string][]float32{"a": {1, 0}, "b": {2, 0}}))

	got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), []string{"a", "b"})

	if err != nil || len(got) != 2 || got[0][0] != 1 || got[1][0] != 2 {
		t.Fatalf("vectors %v, %v; expected them in the order of the texts, not of the answer", got, err)
	}
}

func TestAnOpenAIEmbedderAsksNothingForNoTexts(t *testing.T) {
	server := serveEmbeddings(t, vectorsFor(t, nil))

	got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), nil)

	if err != nil || got != nil || len(server.asked) != 0 {
		t.Fatalf("got %v, %v after %d requests; expected nothing and no request", got, err, len(server.asked))
	}
}

func TestAnOpenAIEmbedderRefusesBadAnswers(t *testing.T) {
	const usable = `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[1]}]}`
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"status", http.StatusInternalServerError, usable},
		{"malformed", http.StatusOK, `{"data":`},
		{"count", http.StatusOK, `{"data":[{"index":0,"embedding":[1]}]}`},
		{"duplicate", http.StatusOK, `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[1]}]}`},
		{"past the end", http.StatusOK, `{"data":[{"index":0,"embedding":[1]},{"index":2,"embedding":[1]}]}`},
		{"negative", http.StatusOK, `{"data":[{"index":-1,"embedding":[1]},{"index":1,"embedding":[1]}]}`},
		{"empty", http.StatusOK, `{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[]}]}`},
		{"too large", http.StatusOK, usable + strings.Repeat(" ", 16<<20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := serveEmbeddings(t, replying(t, tc.status, tc.body))

			got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), []string{"a", "b"})

			if got != nil || err == nil {
				t.Fatalf("got %v, %v; expected a refusal and no vectors", got, err)
			}
		})
	}
}

func TestAnOpenAIEmbedderReportsVectorsOfDifferentSizesAsErrDimensions(t *testing.T) {
	server := serveEmbeddings(t, replying(t, http.StatusOK, `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[1,2]}]}`))

	got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), []string{"a", "b"})

	if got != nil || !errors.Is(err, cold.ErrDimensions) {
		t.Fatalf("got %v, %v; expected no vectors and ErrDimensions", got, err)
	}
}

func TestAnOpenAIEmbedderClipsTheBodyOfAFailure(t *testing.T) {
	body := strings.Repeat("x", 4000)
	server := serveEmbeddings(t, replying(t, http.StatusBadGateway, body))

	got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}).Embed(t.Context(), []string{"a"})

	if got != nil || err == nil || len(err.Error()) > len(body)/8 {
		t.Fatalf("got %v, %v; expected an error that quotes only a short part of the body", got, err)
	}
}

type answering struct {
	status int
	body   io.Reader
}

func (a answering) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Status: http.StatusText(a.status), Body: io.NopCloser(a.body)}, nil
}

func TestAnOpenAIEmbedderReadsOnlyTheStartOfAFailure(t *testing.T) {
	const size = 1 << 20
	body := strings.NewReader(strings.Repeat("x", size))
	doer := answering{status: http.StatusInternalServerError, body: body}

	_, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: "http://localhost", Model: "m", Doer: doer}).Embed(t.Context(), []string{"a"})

	if read := size - body.Len(); err == nil || read > 64<<10 {
		t.Fatalf("read %d bytes, %v; expected an error after a short prefix of the body", read, err)
	}
}

func TestAnOpenAIEmbedderAsksAnHTTPSServerThroughItsDoer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		vectorsFor(t, nil)(w, []string{"a"})
	}))
	t.Cleanup(server.Close)

	got, err := newOpenAI(t, cold.OpenAIConfig{BaseURL: server.URL, Model: "m", Doer: server.Client()}).Embed(t.Context(), []string{"a"})

	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v; expected a vector over TLS that only the given client trusts", got, err)
	}
}

type hanging struct{}

func (hanging) Do(r *http.Request) (*http.Response, error) {
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(30 * time.Second):
		return nil, errors.New("the request has no deadline")
	}
}

func TestAnOpenAIEmbedderStopsAtItsTimeout(t *testing.T) {
	e := newOpenAI(t, cold.OpenAIConfig{BaseURL: "http://localhost", Model: "m", Timeout: time.Nanosecond, Doer: hanging{}})

	_, err := e.Embed(t.Context(), []string{"a"})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, expected the deadline of the embedder to end the request", err)
	}
}

func TestAnOpenAIEmbedderNeedsAModelAndAWebAddress(t *testing.T) {
	cases := map[string]cold.OpenAIConfig{
		"no model":    {BaseURL: "http://localhost"},
		"no base URL": {Model: "m"},
		"other":       {BaseURL: "ftp://localhost", Model: "m"},
		"no host":     {BaseURL: "http:///v1", Model: "m"},
		"unparsable":  {BaseURL: "http://[", Model: "m"},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := cold.NewOpenAIEmbedder(cfg)

			if err == nil {
				t.Fatalf("%+v was accepted, expected a refusal", cfg)
			}
		})
	}
}

func insertDocuments(t *testing.T, f fixture, count int) {
	t.Helper()
	err := f.db.Update(t.Context(), func(tx *sql.Tx) error {
		for i := range count {
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO artifacts_fts (uri, title, body) VALUES (?, 'Plan', 'zebra')`, fmt.Sprintf("artifact://%03d", i)); err != nil {
				return err
			}
		}
		return nil
	})
	must.OK(t, err)
}

func batchSizes(asked []embeddingRequest) []int {
	var sizes []int
	for _, request := range asked {
		sizes = append(sizes, len(request.Input))
	}
	return sizes
}

func TestIndexingTheUnindexedGoesInBatchesAndOnlyOnce(t *testing.T) {
	f := open(t)
	insertDocuments(t, f, 3)
	server := serveEmbeddings(t, vectorsFor(t, nil))
	recall := cold.NewRecall(f.db, f.dir, newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}))

	first, firstErr := recall.IndexUnindexed(t.Context(), 2)
	second, secondErr := recall.IndexUnindexed(t.Context(), 2)

	if first != 3 || second != 0 || firstErr != nil || secondErr != nil {
		t.Fatalf("indexed %d (%v) then %d (%v), expected 3 then 0", first, firstErr, second, secondErr)
	}
	if got := batchSizes(server.asked); !slices.Equal(got, []int{2, 1}) {
		t.Fatalf("batches %v, expected 2 then 1 and nothing for the second call", got)
	}
	if got := server.asked[0].Input[0]; got != "Plan\nzebra" {
		t.Fatalf("embedded %q, expected the title and the body", got)
	}
}

func TestIndexingTheUnindexedBatchesByThirtyTwoWhenNoSizeIsGiven(t *testing.T) {
	f := open(t)
	insertDocuments(t, f, 33)
	server := serveEmbeddings(t, vectorsFor(t, nil))
	recall := cold.NewRecall(f.db, f.dir, newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}))

	indexed, err := recall.IndexUnindexed(t.Context(), 0)

	if got := batchSizes(server.asked); err != nil || indexed != 33 || !slices.Equal(got, []int{32, 1}) {
		t.Fatalf("indexed %d in batches %v, %v; expected 33 as 32 and 1", indexed, got, err)
	}
}

func TestIndexingTheUnindexedReportsWhatItDidBeforeAFailure(t *testing.T) {
	f := open(t)
	insertDocuments(t, f, 3)
	working := vectorsFor(t, nil)
	server := serveEmbeddings(t, func(w http.ResponseWriter, input []string) {
		working(w, input)
		working = replying(t, http.StatusServiceUnavailable, "busy")
	})
	recall := cold.NewRecall(f.db, f.dir, newOpenAI(t, cold.OpenAIConfig{BaseURL: server.url, Model: "m"}))

	indexed, err := recall.IndexUnindexed(t.Context(), 2)

	if indexed != 2 || err == nil {
		t.Fatalf("indexed %d, %v; expected the first batch and the error of the second", indexed, err)
	}
}

func TestIndexingTheUnindexedWithoutAnEmbedderDoesNothing(t *testing.T) {
	f := open(t)
	insertDocuments(t, f, 1)

	indexed, err := cold.NewRecall(f.db, f.dir, nil).IndexUnindexed(t.Context(), 2)

	if indexed != 0 || err != nil {
		t.Fatalf("indexed %d, %v; expected nothing without an embedder", indexed, err)
	}
}
