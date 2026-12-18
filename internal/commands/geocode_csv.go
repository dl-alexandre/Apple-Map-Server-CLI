package commands

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

var geocodeCSVHeader = []string{
	"input",
	"status",
	"error",
	"formatted_address",
	"latitude",
	"longitude",
	"result_json",
}

func writeGeocodeCSV(w io.Writer, results []geocodeResult) (bool, error) {
	writer := csv.NewWriter(w)
	if err := writer.Write(geocodeCSVHeader); err != nil {
		return false, err
	}

	hasFailure := false
	for _, result := range results {
		status := ""
		if result.status != 0 {
			status = strconv.Itoa(result.status)
		}
		if result.err != nil {
			hasFailure = true
			if err := writer.Write([]string{result.query, status, result.err.Error(), "", "", "", string(result.body)}); err != nil {
				return hasFailure, err
			}
			continue
		}
		if result.status < 200 || result.status > 299 {
			hasFailure = true
			if err := writer.Write([]string{result.query, status, fmt.Sprintf("status %d", result.status), "", "", "", string(result.body)}); err != nil {
				return hasFailure, err
			}
			continue
		}

		var response struct {
			Results []json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal(result.body, &response); err != nil {
			hasFailure = true
			if writeErr := writer.Write([]string{result.query, status, "invalid JSON response: " + err.Error(), "", "", "", string(result.body)}); writeErr != nil {
				return hasFailure, writeErr
			}
			continue
		}
		if response.Results == nil {
			hasFailure = true
			if err := writer.Write([]string{result.query, status, "response is missing a results array", "", "", "", string(result.body)}); err != nil {
				return hasFailure, err
			}
			continue
		}
		if len(response.Results) == 0 {
			if err := writer.Write([]string{result.query, status, "", "", "", "", ""}); err != nil {
				return hasFailure, err
			}
			continue
		}
		for _, rawResult := range response.Results {
			var item map[string]any
			if err := json.Unmarshal(rawResult, &item); err != nil {
				hasFailure = true
				if writeErr := writer.Write([]string{result.query, status, "invalid result item: " + err.Error(), "", "", "", string(rawResult)}); writeErr != nil {
					return hasFailure, writeErr
				}
				continue
			}
			address := pickString(item, "formattedAddress", "displayAddress", "name")
			latitude, longitude, hasCoordinates := coordinateValues(item)
			lat, lon := "", ""
			if hasCoordinates {
				lat = strconv.FormatFloat(latitude, 'f', 6, 64)
				lon = strconv.FormatFloat(longitude, 'f', 6, 64)
			}
			if err := writer.Write([]string{result.query, status, "", address, lat, lon, string(rawResult)}); err != nil {
				return hasFailure, err
			}
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return hasFailure, err
	}
	return hasFailure, nil
}
