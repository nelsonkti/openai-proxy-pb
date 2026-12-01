package server

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

type tokenRates struct {
	Input       int64 `json:"input"`
	Cached      int64 `json:"cached"`
	Output      int64 `json:"output"`
	ImageInput  int64 `json:"image_input,omitempty"`
	CachedImage int64 `json:"cached_image,omitempty"`
}

var standardNanoUSDPerToken = map[string]tokenRates{
	"gpt-4o-mini":            {150, 75, 600, 0, 0},
	"gpt-4o":                 {2500, 1250, 10000, 0, 0},
	"gpt-4.1":                {2000, 500, 8000, 0, 0},
	"gpt-4.1-mini":           {400, 100, 1600, 0, 0},
	"gpt-4.1-nano":           {100, 25, 400, 0, 0},
	"gpt-5":                  {1250, 125, 10000, 0, 0},
	"gpt-5-mini":             {250, 25, 2000, 0, 0},
	"gpt-5-nano":             {50, 5, 400, 0, 0},
	"gpt-5.2":                {1750, 175, 14000, 0, 0},
	"gpt-5.3-codex":          {1750, 175, 14000, 0, 0},
	"gpt-5.4":                {2500, 250, 15000, 0, 0},
	"gpt-5.4-mini":           {750, 75, 4500, 0, 0},
	"gpt-5.5":                {5000, 500, 30000, 0, 0},
	"gpt-image-1":            {5000, 1250, 40000, 10000, 2500},
	"gpt-image-1.5":          {5000, 1250, 32000, 8000, 2000},
	"gpt-image-2":            {5000, 1250, 30000, 8000, 2000},
	"gpt-image-2.5-sunburst": {5000, 1250, 30000, 8000, 2000},
	"gpt-image-2.5-flare":    {5000, 1250, 30000, 8000, 2000},
}

type usageDetails struct {
	Cached        int64 `json:"cached_tokens"`
	Audio         int64 `json:"audio_tokens"`
	Image         int64 `json:"image_tokens"`
	Text          int64 `json:"text_tokens"`
	CachedDetails *struct {
		Image int64 `json:"image_tokens"`
		Text  int64 `json:"text_tokens"`
	} `json:"cached_tokens_details,omitempty"`
}

type billingRequest struct {
	ID, RequestedModel, Model, Tier    string
	Status                             int
	Details                            usageDetails
	HasDetails, HasBreakdown, HasUsage bool
	DirectImage                        bool
}

type priceQuote struct {
	amount *int64
	rates  *tokenRates
	reason string
}

func publishedRates(model string) (string, tokenRates, bool) {
	if len(model) > 11 && model[len(model)-11] == '-' {
		if _, err := time.Parse("2006-01-02", model[len(model)-10:]); err == nil {
			if model == "gpt-4o-2024-05-13" {
				return model, tokenRates{5000, 0, 15000, 0, 0}, true
			}
			model = model[:len(model)-11]
		}
	}
	rates, ok := standardNanoUSDPerToken[model]
	return model, rates, ok
}

func estimateTokens(req billingRequest, usage tokenUsage) priceQuote {
	unknown := func(reason string) priceQuote { return priceQuote{reason: reason} }
	if req.Status < 200 || req.Status >= 300 {
		return unknown("upstream_error")
	}
	if !req.HasUsage {
		return unknown("no_usage")
	}
	model, rates, ok := publishedRates(req.Model)
	if !ok {
		return unknown("unknown_model")
	}
	if req.Tier != "" && req.Tier != "auto" && req.Tier != "default" {
		return unknown("unsupported_tier")
	}
	if !req.HasBreakdown || usage.PromptTokens < 0 || usage.CompletionTokens < 0 || usage.TotalTokens < 0 || usage.TotalTokens != usage.PromptTokens+usage.CompletionTokens {
		return unknown("usage_breakdown")
	}
	if (model == "gpt-5.4" || model == "gpt-5.5") && usage.PromptTokens > 272000 {
		rates.Input *= 2
		rates.Cached *= 2
		rates.Output = rates.Output * 3 / 2
	}
	details := req.Details
	if req.DirectImage && (model == "gpt-image-2" || strings.HasPrefix(model, "gpt-image-2.5-")) {
		rates.Cached = rates.Input
		rates.CachedImage = rates.ImageInput
		details.Cached = 0
		details.CachedDetails = nil
	}
	if details.Cached < 0 || details.Cached > usage.PromptTokens || details.Audio != 0 {
		return unknown("usage_breakdown")
	}
	text, image, cachedText, cachedImage := usage.PromptTokens, int64(0), details.Cached, int64(0)
	if rates.ImageInput != 0 {
		if !req.HasDetails || details.Image < 0 || details.Text < 0 || details.Text+details.Image != usage.PromptTokens {
			return unknown("usage_breakdown")
		}
		text, image = details.Text, details.Image
		if details.CachedDetails != nil {
			cachedText, cachedImage = details.CachedDetails.Text, details.CachedDetails.Image
		} else if text == 0 {
			cachedImage, cachedText = details.Cached, 0
		} else if image > 0 && details.Cached > 0 {
			return unknown("usage_breakdown")
		}
	}
	if cachedText < 0 || cachedImage < 0 || cachedText > text || cachedImage > image || cachedText+cachedImage != details.Cached {
		return unknown("usage_breakdown")
	}
	var amount int64
	for _, part := range [][2]int64{{text - cachedText, rates.Input}, {cachedText, rates.Cached}, {image - cachedImage, rates.ImageInput}, {cachedImage, rates.CachedImage}, {usage.CompletionTokens, rates.Output}} {
		count, rate := part[0], part[1]
		if count == 0 {
			continue
		}
		if rate <= 0 || count > (math.MaxInt64-amount)/rate {
			return unknown("usage_breakdown")
		}
		amount += count * rate
	}
	return priceQuote{amount: &amount, rates: &rates, reason: "priced"}
}

func (capture *usageCapture) readUsage(object []byte) {
	var raw struct {
		Prompt        *int64        `json:"prompt_tokens"`
		Input         *int64        `json:"input_tokens"`
		Completion    *int64        `json:"completion_tokens"`
		Output        *int64        `json:"output_tokens"`
		Total         int64         `json:"total_tokens"`
		PromptDetails *usageDetails `json:"prompt_tokens_details"`
		InputDetails  *usageDetails `json:"input_tokens_details"`
	}
	if json.Unmarshal(object, &raw) != nil {
		return
	}
	if raw.Prompt == nil {
		raw.Prompt = raw.Input
	}
	if raw.Completion == nil {
		raw.Completion = raw.Output
	}
	if raw.Prompt == nil && raw.Completion == nil && raw.Total == 0 {
		return
	}
	usage := tokenUsage{TotalTokens: raw.Total}
	if raw.Prompt != nil {
		usage.PromptTokens = *raw.Prompt
	}
	if raw.Completion != nil {
		usage.CompletionTokens = *raw.Completion
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	capture.usage = usage
	capture.billing.HasUsage = true
	capture.billing.HasBreakdown = raw.Prompt != nil && raw.Completion != nil
	details := raw.PromptDetails
	if details == nil {
		details = raw.InputDetails
	}
	capture.billing.HasDetails = details != nil
	capture.billing.Details = usageDetails{}
	if details != nil {
		capture.billing.Details = *details
	}
}
