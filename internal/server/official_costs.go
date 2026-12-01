package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultOfficialCostsURL = "https://api.openai.com/v1/organization/costs"

type officialCostResult struct {
	Amount struct {
		Value    float64 `json:"value"`
		Currency string  `json:"currency"`
	} `json:"amount"`
	APIKeyID string `json:"api_key_id"`
}

type officialCostBucket struct {
	Results []officialCostResult `json:"results"`
}

type officialCostsResponse struct {
	Data     []officialCostBucket `json:"data"`
	HasMore  bool                 `json:"has_more"`
	NextPage string               `json:"next_page"`
}

func (s *Server) syncOfficialCosts(ctx context.Context) error {
	apiKey := strings.TrimSpace(os.Getenv("OPENAI_ADMIN_API_KEY"))
	if apiKey == "" {
		return s.setOfficialCostError(fmt.Errorf("OPENAI_ADMIN_API_KEY is not configured"))
	}
	endpoint := strings.TrimSpace(os.Getenv("OPENAI_COSTS_API_URL"))
	if endpoint == "" {
		endpoint = defaultOfficialCostsURL
	}
	client := &http.Client{Timeout: 30 * time.Second}
	total, byKey, syncedAt, err := fetchOfficialCosts(ctx, client, endpoint, apiKey, nowInBeijing())
	if err != nil {
		return s.setOfficialCostError(err)
	}
	return s.usage.setOfficialCost(total, byKey, syncedAt, nil)
}

func (s *Server) setOfficialCostError(err error) error {
	if err == nil {
		return nil
	}
	if dbErr := s.usage.setOfficialCost(0, nil, time.Time{}, err); dbErr != nil {
		s.logger.Error("save official cost error failed", "error", dbErr)
	}
	return err
}

func fetchOfficialCosts(ctx context.Context, client *http.Client, endpoint, apiKey string, now time.Time) (float64, map[string]float64, time.Time, error) {
	if client == nil {
		client = http.DefaultClient
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return 0, nil, time.Time{}, fmt.Errorf("invalid OpenAI costs endpoint")
	}
	beijingNow := now.In(beijingLocation)
	start := time.Date(beijingNow.Year(), beijingNow.Month(), 1, 0, 0, 0, 0, beijingLocation)
	query := base.Query()
	query.Set("start_time", strconv.FormatInt(start.Unix(), 10))
	query.Set("end_time", strconv.FormatInt(beijingNow.Unix(), 10))
	query.Set("bucket_width", "1d")
	query.Set("group_by[]", "api_key_id")
	query.Set("limit", "31")
	base.RawQuery = query.Encode()

	var total float64
	byKey := make(map[string]float64)
	nextURL := base.String()
	for page := 0; page < 100 && nextURL != ""; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, nextURL, nil)
		if err != nil {
			return 0, nil, time.Time{}, fmt.Errorf("create OpenAI costs request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")
		response, err := client.Do(req)
		if err != nil {
			return 0, nil, time.Time{}, fmt.Errorf("request OpenAI costs: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		_ = response.Body.Close()
		if readErr != nil {
			return 0, nil, time.Time{}, fmt.Errorf("read OpenAI costs response: %w", readErr)
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return 0, nil, time.Time{}, fmt.Errorf("OpenAI costs returned HTTP %d: %s", response.StatusCode, compactErrorBody(body))
		}
		var payload officialCostsResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return 0, nil, time.Time{}, fmt.Errorf("decode OpenAI costs response: %w", err)
		}
		for _, bucket := range payload.Data {
			for _, result := range bucket.Results {
				if result.Amount.Currency != "" && !strings.EqualFold(result.Amount.Currency, "usd") {
					continue
				}
				total += result.Amount.Value
				if keyID := strings.TrimSpace(result.APIKeyID); keyID != "" {
					byKey[keyID] += result.Amount.Value
				}
			}
		}
		if !payload.HasMore || strings.TrimSpace(payload.NextPage) == "" {
			break
		}
		pageURL := base
		pageQuery := pageURL.Query()
		pageQuery.Set("page", payload.NextPage)
		pageURL.RawQuery = pageQuery.Encode()
		nextURL = pageURL.String()
	}
	return total, byKey, beijingNow, nil
}

func compactErrorBody(body []byte) string {
	value := strings.Join(strings.Fields(string(body)), " ")
	if len(value) > 300 {
		return value[:300] + "..."
	}
	if value == "" {
		return "empty response"
	}
	return value
}
