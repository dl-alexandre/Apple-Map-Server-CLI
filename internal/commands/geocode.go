package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/auth"
	"github.com/dl-alexandre/Apple-Map-Server-CLI/internal/httpclient"
	"github.com/olekukonko/tablewriter"
	"github.com/schollz/progressbar/v3"
	"golang.org/x/term"
)

const geocodeUsage = `Usage:
  ams geocode [--json|--csv] [--limit N] [--file <path>] [--output <path>] [--concurrency N] <address>

Geocode one address or process a text/CSV batch file.
`

var geocodeRequest = doGeocodeRequest
var progressEnabled = defaultProgressEnabled

func NewGeocodeCommand() Command {
	return Command{
		Name:      "geocode",
		UsageLine: "geocode [--json|--csv] [--limit N] [--file <path>] [--output <path>] [--concurrency N] <address>",
		Summary:   "Geocode an address or a batch file",
		Usage:     geocodeUsage,
		Run: func(args []string, stdout, stderr io.Writer) int {
			var options struct {
				JSON        bool     `help:"Output JSON; batches use JSON Lines"`
				CSV         bool     `help:"Write batch results as CSV"`
				Limit       int      `default:"5"`
				File        string   `help:"Path to a text file or CSV with a query/address column"`
				Output      string   `help:"Write batch output to this file instead of stdout"`
				Concurrency int      `default:"4"`
				MaxQueries  int      `default:"10000" help:"Maximum number of input queries to process"`
				Query       []string `arg:"" optional:"" name:"address"`
			}
			if err := parseOptions(args, &options); err != nil {
				if errors.Is(err, errHelpRequested) {
					fmt.Fprint(stdout, geocodeUsage)
					return ExitSuccess
				}
				fmt.Fprintln(stderr, err)
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			if options.Limit < 1 {
				fmt.Fprintln(stderr, "limit must be at least 1")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			if options.Concurrency < 1 {
				fmt.Fprintln(stderr, "concurrency must be at least 1")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}
			if options.Concurrency > 128 {
				fmt.Fprintln(stderr, "concurrency cannot exceed 128")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}
			if options.MaxQueries < 1 {
				fmt.Fprintln(stderr, "max-queries must be at least 1")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}
			if options.JSON && options.CSV {
				fmt.Fprintln(stderr, "--json and --csv cannot be used together")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			if options.File != "" && len(options.Query) > 0 {
				fmt.Fprintln(stderr, "geocode does not accept address arguments when --file is set")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			if options.File == "" && len(options.Query) == 0 {
				fmt.Fprintln(stderr, "geocode requires an address")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}
			if options.Output != "" && options.File == "" {
				fmt.Fprintln(stderr, "--output requires --file")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}
			if options.CSV && options.File == "" {
				fmt.Fprintln(stderr, "--csv is only available with --file")
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			client, err := newHTTPClient()
			if err != nil {
				fmt.Fprintln(stderr, err)
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			cfg, err := auth.LoadConfigFromEnv()
			if err != nil {
				fmt.Fprintln(stderr, err)
				fmt.Fprint(stderr, geocodeUsage)
				return ExitUsageError
			}

			// Print token expiry warning
			fmt.Fprint(stderr, TokenExpiryWarning)

			now := nowFunc().UTC()
			token, _, err := accessTokenProvider(cfg, client, now)
			if err != nil {
				if auth.IsMissingEnv(err) {
					fmt.Fprintln(stderr, err)
					fmt.Fprint(stderr, geocodeUsage)
					return ExitUsageError
				}
				fmt.Fprintln(stderr, err)
				return ExitRuntimeError
			}

			if options.File != "" {
				return runGeocodeBatchOptions(options.File, options.Limit, options.Concurrency, options.JSON, options.CSV, options.Output, options.MaxQueries, token.Value, client, stdout, stderr)
			}

			query := strings.Join(options.Query, " ")
			status, body, err := geocodeRequest(client, token.Value, query)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return ExitRuntimeError
			}
			if status < 200 || status > 299 {
				fmt.Fprintf(stderr, "geocode failed with status %d\n", status)
				if len(body) > 0 {
					fmt.Fprintln(stderr, string(body))
				}
				return ExitRuntimeError
			}

			if options.JSON {
				pretty, ok := formatJSON(body)
				if ok {
					fmt.Fprintln(stdout, pretty)
					return ExitSuccess
				}
				fmt.Fprintln(stdout, string(body))
				return ExitSuccess
			}

			ok := writeGeocodeTable(stdout, body, options.Limit)
			if !ok {
				fmt.Fprintln(stdout, string(body))
				return ExitSuccess
			}
			return ExitSuccess
		},
	}
}

func runGeocodeBatch(path string, limit int, concurrency int, jsonOut bool, token string, client *httpclient.Client, stdout, stderr io.Writer) int {
	return runGeocodeBatchOptions(path, limit, concurrency, jsonOut, false, "", 10000, token, client, stdout, stderr)
}

func runGeocodeBatchOptions(path string, limit, concurrency int, jsonOut, csvOut bool, outputPath string, maxQueries int, token string, client *httpclient.Client, stdout, stderr io.Writer) int {
	file, cleanPath, err := openBatchInput(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		fmt.Fprint(stderr, geocodeUsage)
		return ExitUsageError
	}
	defer file.Close()
	if err := validateBatchOutputPath(cleanPath, file, outputPath); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsageError
	}

	queries, err := readBatchQueries(cleanPath, file, maxQueries)
	if err != nil {
		fmt.Fprintln(stderr, err)
		fmt.Fprint(stderr, geocodeUsage)
		return ExitUsageError
	}

	var bar *progressbar.ProgressBar
	if len(queries) > 0 && progressEnabled(jsonOut, stdout, stderr) {
		bar = progressbar.NewOptions(len(queries),
			progressbar.OptionSetWriter(stderr),
			progressbar.OptionSetDescription("geocode"),
			progressbar.OptionShowCount(),
			progressbar.OptionClearOnFinish(),
		)
	}

	jobs := make(chan geocodeJob)
	results := make(chan geocodeResult)
	var wg sync.WaitGroup
	workerCount := concurrency
	if workerCount > len(queries) {
		workerCount = len(queries)
	}
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				status, body, reqErr := geocodeRequest(client, token, job.query)
				results <- geocodeResult{idx: job.idx, query: job.query, status: status, body: body, err: reqErr}
			}
		}()
	}
	go func() {
		for idx, query := range queries {
			jobs <- geocodeJob{idx: idx, query: query}
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	collected := make([]geocodeResult, len(queries))
	for result := range results {
		if result.idx < 0 || result.idx >= len(collected) {
			continue
		}
		collected[result.idx] = result
		if bar != nil {
			_ = bar.Add(1)
		}
	}
	if bar != nil {
		_ = bar.Finish()
	}

	var rendered bytes.Buffer
	var hasFailure bool
	if csvOut {
		hasFailure, err = writeGeocodeCSV(&rendered, collected)
	} else if jsonOut {
		for _, result := range collected {
			switch {
			case result.err != nil:
				hasFailure = true
				err = writeJSONLine(&rendered, result.query, nil, result.err.Error(), 0)
			case result.status < 200 || result.status > 299:
				hasFailure = true
				err = writeJSONLine(&rendered, result.query, nil, fmt.Sprintf("status %d", result.status), result.status)
			default:
				err = writeJSONLine(&rendered, result.query, result.body, "", result.status)
			}
			if err != nil {
				break
			}
		}
	} else {
		for _, result := range collected {
			if _, err = fmt.Fprintf(&rendered, "input: %s\n", result.query); err != nil {
				break
			}
			if result.err != nil {
				hasFailure = true
				_, err = fmt.Fprintf(&rendered, "error: %s\n", result.err)
			} else if result.status < 200 || result.status > 299 {
				hasFailure = true
				_, err = fmt.Fprintf(&rendered, "error: status %d\n", result.status)
			} else if !writeGeocodeTable(&rendered, result.body, limit) {
				_, err = fmt.Fprintln(&rendered, string(result.body))
			}
			if err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "failed to format batch results: %v\n", err)
		return ExitRuntimeError
	}
	if err := writeBatchOutput(cleanPath, file, outputPath, stdout, rendered.Bytes()); err != nil {
		fmt.Fprintf(stderr, "failed to write batch output: %v\n", err)
		return ExitRuntimeError
	}
	if hasFailure {
		return ExitRuntimeError
	}
	return ExitSuccess
}

func validateBatchOutputPath(inputPath string, input *os.File, outputPath string) error {
	if outputPath == "" {
		return nil
	}
	outputPath = filepath.Clean(outputPath)
	inputAbs, err := filepath.Abs(inputPath)
	if err != nil {
		return fmt.Errorf("resolve input path: %w", err)
	}
	outputAbs, err := filepath.Abs(outputPath)
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}
	if inputAbs == outputAbs {
		return errors.New("output path must differ from the input path")
	}
	if info, err := os.Stat(outputPath); err == nil {
		if info.IsDir() {
			return errors.New("output path refers to a directory")
		}
		inputInfo, statErr := input.Stat()
		if statErr == nil && os.SameFile(inputInfo, info) {
			return errors.New("output path must not refer to the input file")
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect output path: %w", err)
	}
	if _, err := os.Stat(filepath.Dir(outputPath)); err != nil {
		return fmt.Errorf("output directory is not available: %w", err)
	}
	return nil
}

func writeBatchOutput(inputPath string, input *os.File, outputPath string, stdout io.Writer, data []byte) error {
	if outputPath == "" {
		_, err := stdout.Write(data)
		return err
	}
	if err := validateBatchOutputPath(inputPath, input, outputPath); err != nil {
		return err
	}
	outputPath = filepath.Clean(outputPath)
	temporary, err := os.CreateTemp(filepath.Dir(outputPath), ".ams-geocode-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, outputPath)
}

func doGeocodeRequest(client *httpclient.Client, token, query string) (int, []byte, error) {
	params := url.Values{}
	params.Set("q", query)
	if params.Get("q") == "" {
		return 0, nil, errors.New("query is empty")
	}
	req, err := client.NewRequest(http.MethodGet, "/v1/geocode", params, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", userAgent())

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}

	return resp.StatusCode, body, nil
}

type geocodeJob struct {
	idx   int
	query string
}

type geocodeResult struct {
	idx    int
	query  string
	status int
	body   []byte
	err    error
}

func writeJSONLine(w io.Writer, input string, result []byte, errText string, status int) error {
	payload := map[string]any{
		"input": input,
	}
	if errText != "" {
		payload["error"] = errText
		if status != 0 {
			payload["status"] = status
		}
	} else if len(result) > 0 {
		payload["result"] = json.RawMessage(result)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

func defaultProgressEnabled(jsonOut bool, stdout, stderr io.Writer) bool {
	if jsonOut && !isTerminalWriter(stdout) {
		return false
	}
	return isTerminalWriter(stderr)
}

func isTerminalWriter(w io.Writer) bool {
	file, ok := w.(*os.File)
	if !ok {
		return false
	}
	fd := file.Fd()
	// Safe conversion: on supported platforms, file descriptor values are small
	// G115: uintptr -> int conversion is safe for standard file descriptors (0, 1, 2)
	// #nosec G115 - file.Fd() returns small values for stdin/stdout/stderr
	return term.IsTerminal(int(fd))
}

func formatJSON(body []byte) (string, bool) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, body, "", "  "); err != nil {
		return "", false
	}
	return buf.String(), true
}

func writeGeocodeTable(w io.Writer, body []byte, limit int) bool {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}

	resultsAny, ok := payload["results"]
	if !ok {
		return false
	}

	results, ok := resultsAny.([]any)
	if !ok {
		return false
	}

	if len(results) == 0 {
		fmt.Fprintln(w, "no results")
		return true
	}

	table := tablewriter.NewWriter(w)
	table.Header("Address", "Latitude", "Longitude")

	rows := 0
	maxRows := limit
	if maxRows <= 0 {
		maxRows = 1
	}
	for _, entry := range results {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}

		address := pickString(item, "formattedAddress", "displayAddress", "name")
		lat, lon, hasCoord := coordinateValues(item)

		if address == "" && !hasCoord {
			continue
		}

		latStr := "-"
		lonStr := "-"
		if hasCoord {
			latStr = fmt.Sprintf("%.6f", lat)
			lonStr = fmt.Sprintf("%.6f", lon)
		}

		if address == "" {
			address = "-"
		}

		if err := table.Append([]string{address, latStr, lonStr}); err != nil {
			return false
		}
		rows++
		if rows >= maxRows {
			break
		}
	}

	if rows == 0 {
		fmt.Fprintln(w, "no results")
		return true
	}

	if err := table.Render(); err != nil {
		return false
	}
	return true
}

func pickString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := payload[key]; ok {
			if str, ok := value.(string); ok && str != "" {
				return str
			}
		}
	}
	return ""
}

func coordinateValues(payload map[string]any) (float64, float64, bool) {
	coordAny, ok := payload["coordinate"]
	if !ok {
		return 0, 0, false
	}

	coordMap, ok := coordAny.(map[string]any)
	if !ok {
		return 0, 0, false
	}

	lat, okLat := coordMap["latitude"].(float64)
	lon, okLon := coordMap["longitude"].(float64)
	if !okLat || !okLon {
		return 0, 0, false
	}

	return lat, lon, true
}
