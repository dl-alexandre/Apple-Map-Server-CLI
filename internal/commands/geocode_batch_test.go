package commands

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/auth"
	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/httpclient"
)

func TestReadQueries(t *testing.T) {
	input := strings.NewReader("\n# comment\nfirst\n  second  \n#another\n\nthird\n")
	queries, err := readQueries(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(queries) != 3 {
		t.Fatalf("expected 3 queries, got %d", len(queries))
	}
	if queries[0] != "first" || queries[1] != "second" || queries[2] != "third" {
		t.Fatalf("unexpected queries: %#v", queries)
	}
}

func TestReadCSVQueriesFixture(t *testing.T) {
	file, err := os.Open("testdata/geocode_queries.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	queries, err := readBatchQueries("testdata/geocode_queries.csv", file, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1 Infinite Loop, Cupertino", "1600 Amphitheatre Parkway, Mountain View"}
	if len(queries) != len(want) {
		t.Fatalf("read %d queries, want %d: %#v", len(queries), len(want), queries)
	}
	for i := range want {
		if queries[i] != want[i] {
			t.Errorf("query %d = %q, want %q", i, queries[i], want[i])
		}
	}
}

func TestReadCSVQueriesRequiresAddressColumn(t *testing.T) {
	_, err := readCSVQueries(strings.NewReader("id,city\n1,Cupertino\n"), 10)
	if err == nil || !strings.Contains(err.Error(), "query, address, or input") {
		t.Fatalf("expected missing query column error, got %v", err)
	}
}

func TestReadQueriesEnforcesMaximum(t *testing.T) {
	_, err := readQueriesWithLimit(strings.NewReader("one\ntwo\n"), 1)
	if err == nil || !strings.Contains(err.Error(), "maximum of 1") {
		t.Fatalf("expected max query error, got %v", err)
	}
}

func TestGeocodeBatchCSVOutputMatchesFixture(t *testing.T) {
	setupGeocodeBatchStubs(t)
	geocodeRequest = func(_ *httpclient.Client, _, query string) (int, []byte, error) {
		if strings.HasPrefix(query, "1 Infinite Loop") {
			return http.StatusOK, []byte(`{"results":[{"formattedAddress":"1 Infinite Loop, Cupertino, CA","coordinate":{"latitude":37.3317,"longitude":-122.0301},"name":"Apple"}]}`), nil
		}
		return http.StatusOK, []byte(`{"results":[]}`), nil
	}
	t.Cleanup(func() { geocodeRequest = doGeocodeRequest })

	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	code := cmd.Run([]string{"--file", "testdata/geocode_queries.csv", "--csv"}, stdout, stderr)
	if code != ExitSuccess {
		t.Fatalf("expected exit %d, got %d; stderr=%s", ExitSuccess, code, stderr.String())
	}
	want, err := os.ReadFile("testdata/geocode_results.golden.csv")
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != string(want) {
		t.Fatalf("CSV output differs from fixture\ngot:\n%s\nwant:\n%s", stdout.String(), want)
	}
}

func TestGeocodeBatchCSVWritesAtomicOutputFile(t *testing.T) {
	setupGeocodeBatchStubs(t)
	outputPath := filepath.Join(t.TempDir(), "results.csv")
	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	code := cmd.Run([]string{"--file", "testdata/geocode_queries.csv", "--csv", "--output", outputPath}, stdout, stderr)
	if code != ExitSuccess {
		t.Fatalf("expected exit %d, got %d; stderr=%s", ExitSuccess, code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected file output to leave stdout empty, got %q", stdout.String())
	}
	contents, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(contents), "input,status,error,formatted_address,latitude,longitude,result_json\n") {
		t.Fatalf("unexpected CSV file output: %q", contents)
	}
}

func TestGeocodeBatchCSVKeepsFailureRows(t *testing.T) {
	setupGeocodeBatchStubs(t)
	geocodeRequest = func(_ *httpclient.Client, _, query string) (int, []byte, error) {
		if strings.HasPrefix(query, "1 Infinite Loop") {
			return http.StatusTooManyRequests, []byte(`{"error":"rate limited"}`), nil
		}
		return http.StatusOK, []byte(`{"results":[]}`), nil
	}
	t.Cleanup(func() { geocodeRequest = doGeocodeRequest })

	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	code := NewGeocodeCommand().Run([]string{"--file", "testdata/geocode_queries.csv", "--csv"}, stdout, stderr)
	if code != ExitRuntimeError {
		t.Fatalf("expected exit %d, got %d", ExitRuntimeError, code)
	}
	rows, err := csv.NewReader(strings.NewReader(stdout.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[1][1] != "429" || rows[1][2] != "status 429" || rows[2][1] != "200" {
		t.Fatalf("expected both success and failure rows, got %#v", rows)
	}
}

func TestGeocodeBatchDoesNotOverwriteInput(t *testing.T) {
	setupGeocodeBatchStubs(t)
	var requests atomic.Int32
	geocodeRequest = func(_ *httpclient.Client, _, _ string) (int, []byte, error) {
		requests.Add(1)
		return http.StatusOK, []byte(`{"results":[]}`), nil
	}
	t.Cleanup(func() { geocodeRequest = doGeocodeRequest })

	path, err := filepath.Abs("testdata/geocode_queries.csv")
	if err != nil {
		t.Fatal(err)
	}
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	code := NewGeocodeCommand().Run([]string{"--file", path, "--csv", "--output", path}, stdout, stderr)
	if code != ExitUsageError || requests.Load() != 0 {
		t.Fatalf("input overwrite was not blocked before API requests: exit=%d calls=%d stderr=%q", code, requests.Load(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "must differ") {
		t.Fatalf("expected overwrite error, got %q", stderr.String())
	}
}

func TestGeocodeBatchJSONProgressToStderr(t *testing.T) {
	path := writeTempQueries(t, "one\n")
	setupGeocodeBatchStubs(t)
	progressEnabled = func(jsonOut bool, stdout, stderr io.Writer) bool {
		return true
	}
	t.Cleanup(func() {
		progressEnabled = defaultProgressEnabled
	})

	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	code := cmd.Run([]string{"--file", path, "--json"}, stdout, stderr)

	if code != ExitSuccess {
		t.Fatalf("expected exit %d, got %d", ExitSuccess, code)
	}
	if stdout.Len() == 0 {
		t.Fatalf("expected JSONL output")
	}
	if strings.Contains(stdout.String(), "geocode") {
		t.Fatalf("did not expect progress output in stdout: %q", stdout.String())
	}
}

func TestGeocodeBatchConcurrencyInvalid(t *testing.T) {
	path := writeTempQueries(t, "one\n")
	setupGeocodeBatchStubs(t)

	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	code := cmd.Run([]string{"--file", path, "--concurrency", "0"}, stdout, stderr)

	if code != ExitUsageError {
		t.Fatalf("expected exit %d, got %d", ExitUsageError, code)
	}
	if !strings.Contains(stderr.String(), "concurrency must be at least 1") {
		t.Fatalf("expected concurrency error, got %q", stderr.String())
	}
}

func TestGeocodeBatchOrderingWithConcurrency(t *testing.T) {
	path := writeTempQueries(t, "one\ntwo\nthree\n")
	setupGeocodeBatchStubs(t)

	geocodeRequest = func(client *httpclient.Client, token, query string) (int, []byte, error) {
		switch query {
		case "one":
			time.Sleep(30 * time.Millisecond)
		case "two":
			time.Sleep(10 * time.Millisecond)
		case "three":
			// no delay
		}
		return 200, []byte(`{"results":[]}`), nil
	}
	t.Cleanup(func() {
		geocodeRequest = doGeocodeRequest
	})

	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	code := cmd.Run([]string{"--file", path, "--json", "--concurrency", "2"}, stdout, stderr)

	if code != ExitSuccess {
		t.Fatalf("expected exit %d, got %d", ExitSuccess, code)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 json lines, got %d", len(lines))
	}

	for i, line := range lines {
		var payload map[string]any
		if err := json.Unmarshal([]byte(line), &payload); err != nil {
			t.Fatalf("invalid json line: %v", err)
		}
		input, ok := payload["input"].(string)
		if !ok {
			t.Fatalf("missing input field")
		}
		if input != []string{"one", "two", "three"}[i] {
			t.Fatalf("expected input %q at %d, got %q", []string{"one", "two", "three"}[i], i, input)
		}
	}
}

func TestGeocodeBatchMixedFailureExitCode(t *testing.T) {
	path := writeTempQueries(t, "one\ntwo\n")
	setupGeocodeBatchStubs(t)

	var call int32
	geocodeRequest = func(client *httpclient.Client, token, query string) (int, []byte, error) {
		current := atomic.AddInt32(&call, 1)
		if current == 1 {
			return 200, []byte(`{"results":[]}`), nil
		}
		return 500, []byte("oops"), nil
	}
	t.Cleanup(func() {
		geocodeRequest = doGeocodeRequest
	})

	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	code := cmd.Run([]string{"--file", path}, stdout, stderr)

	if code != ExitRuntimeError {
		t.Fatalf("expected exit %d, got %d", ExitRuntimeError, code)
	}
	if strings.Count(stdout.String(), "input:") != 2 {
		t.Fatalf("expected output for all inputs, got %q", stdout.String())
	}
}

func TestGeocodeBatchMissingFile(t *testing.T) {
	setupGeocodeBatchStubs(t)
	cmd := NewGeocodeCommand()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	code := cmd.Run([]string{"--file", filepath.Join(t.TempDir(), "missing.txt")}, stdout, stderr)

	if code != ExitUsageError {
		t.Fatalf("expected exit %d, got %d", ExitUsageError, code)
	}
}

func setupGeocodeBatchStubs(t *testing.T) {
	t.Helper()
	t.Setenv("AMS_MAPS_TOKEN", "maps-token")

	accessTokenProvider = func(cfg auth.Config, client *httpclient.Client, now time.Time) (auth.Token, auth.AccessTokenSource, error) {
		return auth.Token{Value: "token", ExpiresIn: 3600, ExpiresAt: now.Add(time.Hour)}, auth.AccessTokenFetched, nil
	}
	newHTTPClient = func() (*httpclient.Client, error) {
		return &httpclient.Client{BaseURL: "https://example.com"}, nil
	}
	geocodeRequest = func(client *httpclient.Client, token, query string) (int, []byte, error) {
		return 200, []byte(`{"results":[]}`), nil
	}
	progressEnabled = func(jsonOut bool, stdout, stderr io.Writer) bool {
		return false
	}

	t.Cleanup(func() {
		accessTokenProvider = auth.GetAccessToken
		newHTTPClient = httpclient.New
		geocodeRequest = doGeocodeRequest
		progressEnabled = defaultProgressEnabled
	})
}

func writeTempQueries(t *testing.T, content string) string {
	file := filepath.Join(t.TempDir(), "queries.txt")
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	return file
}
