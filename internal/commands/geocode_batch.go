package commands

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxGeocodeQueryLength = 4096

func readQueries(r io.Reader) ([]string, error) {
	return readQueriesWithLimit(r, 10000)
}

func readQueriesWithLimit(r io.Reader, maxQueries int) ([]string, error) {
	if maxQueries < 1 {
		return nil, errors.New("maximum query count must be at least 1")
	}
	scanner := bufio.NewScanner(r)
	buffer := make([]byte, 0, 64*1024)
	scanner.Buffer(buffer, 4*1024*1024)

	var queries []string
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if len(line) > maxGeocodeQueryLength {
			return nil, fmt.Errorf("query on line %d exceeds %d bytes", lineNumber, maxGeocodeQueryLength)
		}
		if len(queries) == maxQueries {
			return nil, fmt.Errorf("input contains more than the maximum of %d queries", maxQueries)
		}
		queries = append(queries, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return queries, nil
}

func readBatchQueries(path string, r io.Reader, maxQueries int) ([]string, error) {
	if strings.EqualFold(filepath.Ext(path), ".csv") {
		return readCSVQueries(r, maxQueries)
	}
	return readQueriesWithLimit(r, maxQueries)
}

func readCSVQueries(r io.Reader, maxQueries int) ([]string, error) {
	if maxQueries < 1 {
		return nil, errors.New("maximum query count must be at least 1")
	}
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	first, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read CSV header or first row: %w", err)
	}

	queryIndex := -1
	for i, field := range first {
		switch strings.ToLower(strings.TrimSpace(field)) {
		case "query", "address", "input":
			queryIndex = i
		}
		if queryIndex >= 0 {
			break
		}
	}
	var queries []string
	if queryIndex < 0 {
		if len(first) != 1 {
			return nil, errors.New("CSV input must have a query, address, or input column")
		}
		queryIndex = 0
		if query := strings.TrimSpace(first[0]); query != "" {
			if len(query) > maxGeocodeQueryLength {
				return nil, fmt.Errorf("query on CSV row 1 exceeds %d bytes", maxGeocodeQueryLength)
			}
			queries = append(queries, query)
		}
	}

	for rowNumber := 2; ; rowNumber++ {
		row, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read CSV row %d: %w", rowNumber, readErr)
		}
		if queryIndex >= len(row) {
			return nil, fmt.Errorf("CSV row %d is missing the query column", rowNumber)
		}
		query := strings.TrimSpace(row[queryIndex])
		if query == "" || strings.HasPrefix(query, "#") {
			continue
		}
		if len(query) > maxGeocodeQueryLength {
			return nil, fmt.Errorf("query on CSV row %d exceeds %d bytes", rowNumber, maxGeocodeQueryLength)
		}
		if len(queries) == maxQueries {
			return nil, fmt.Errorf("input contains more than the maximum of %d queries", maxQueries)
		}
		queries = append(queries, query)
	}
	if len(queries) > maxQueries {
		return nil, fmt.Errorf("input contains more than the maximum of %d queries", maxQueries)
	}
	return queries, nil
}

func openBatchInput(path string) (*os.File, string, error) {
	cleanPath := filepath.Clean(path)
	file, err := os.Open(cleanPath)
	if err != nil {
		return nil, cleanPath, err
	}
	return file, cleanPath, nil
}
