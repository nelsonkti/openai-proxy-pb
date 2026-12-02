package server

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

type modelRates[T ~int64] struct {
	Input       T    `json:"input"`
	Cached      T    `json:"cached"`
	Output      T    `json:"output"`
	ImageInput  T    `json:"image_input,omitempty"`
	CachedImage T    `json:"cached_image,omitempty"`
	Write30m    T    `json:"write_30m,omitempty"`
	Write12h    T    `json:"write_12h,omitempty"`
	LongContext bool `json:"long_context_272k,omitempty"`
}

type tokenRates = modelRates[int64]

type usageDetails struct {
	Write        int64 `json:"cache_write_tokens,omitempty"`
	WriteDetails *struct {
		Short int64 `json:"ttl_30m_tokens"`
		Long  int64 `json:"ttl_12h_tokens"`
	} `json:"cache_write_tokens_details,omitempty"`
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
	Failed                             bool
	Details                            usageDetails
	HasDetails, HasBreakdown, HasUsage bool
	DirectImage                        bool
}

type priceQuote struct {
	amount *int64
	rates  *tokenRates
	reason string
}

func (prices priceTable) publishedRates(model string) (string, tokenRates, bool) {
	exact, found := prices[model]
	if len(model) > 11 && model[len(model)-11] == '-' {
		if _, err := time.Parse("2006-01-02", model[len(model)-10:]); err == nil {
			model = model[:len(model)-11]
		}
	}
	if found {
		return model, exact, true
	}
	rates, ok := prices[model]
	return model, rates, ok
}

func (prices priceTable) estimateTokens(req billingRequest, usage tokenUsage) priceQuote {
	unknown := func(reason string) priceQuote { return priceQuote{reason: reason} }
	if req.Failed || req.Status != 0 && (req.Status < 200 || req.Status >= 300) {
		return priceQuote{amount: new(int64), reason: "priced"}
	}
	if req.Status == 0 || !req.HasUsage {
		return unknown("no_usage")
	}
	model, rates, ok := prices.publishedRates(req.Model)
	if !ok {
		return unknown("unknown_model")
	}
	if req.Tier != "" && req.Tier != "auto" && req.Tier != "default" && req.Tier != "standard" {
		return unknown("unsupported_tier")
	}
	if !req.HasBreakdown || usage.PromptTokens < 0 || usage.CompletionTokens < 0 || usage.TotalTokens < 0 || usage.TotalTokens != usage.PromptTokens+usage.CompletionTokens {
		return unknown("usage_breakdown")
	}
	if rates.LongContext && usage.PromptTokens > 272000 {
		rates.Input *= 2
		rates.Cached *= 2
		rates.Write30m *= 2
		rates.Write12h *= 2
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
	var write30m, write12h int64
	if details.WriteDetails != nil {
		write30m, write12h = details.WriteDetails.Short, details.WriteDetails.Long
	}
	if details.Write < 0 || details.Write > text-cachedText || write30m < 0 || write30m > details.Write || write12h != details.Write-write30m {
		return unknown("usage_breakdown")
	}
	var amount int64
	for _, part := range [][2]int64{{text - cachedText - details.Write, rates.Input}, {cachedText, rates.Cached}, {write30m, rates.Write30m}, {write12h, rates.Write12h}, {image - cachedImage, rates.ImageInput}, {cachedImage, rates.CachedImage}, {usage.CompletionTokens, rates.Output}} {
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
