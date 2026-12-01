package server

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed model_prices.json
var builtinPrices []byte

type priceTable map[string]tokenRates

type unitPrice int64

func (price *unitPrice) UnmarshalJSON(data []byte) error {
	whole, fraction, _ := strings.Cut(string(data), ".")
	if len(whole) > 12 || len(fraction) > 3 || strings.ContainsAny(string(data), "-+eE/\"") {
		return fmt.Errorf("expected non-negative USD per million tokens with at most 3 decimal places")
	}
	value, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 3-len(fraction)), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid unit price: %w", err)
	}
	*price = unitPrice(value)
	return nil
}

func (prices priceTable) overlay(data []byte) error {
	var rows map[string]modelRates[unitPrice]
	if !json.Valid(data) {
		return fmt.Errorf("invalid pricing JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		return err
	}
	if rows == nil {
		return fmt.Errorf("expected a model-to-price object")
	}
	for model, row := range rows {
		if model == "" || model != strings.TrimSpace(model) || row.Input == 0 || row.Output == 0 || row.CachedImage > 0 && row.ImageInput == 0 {
			return fmt.Errorf("invalid rates for model %q: input and output are required; cached_image requires image_input", model)
		}
		if row.LongContext && (row.Output%2 != 0 || row.ImageInput != 0) {
			return fmt.Errorf("unsupported long-context rates for %q", model)
		}
		prices[model] = tokenRates{int64(row.Input), int64(row.Cached), int64(row.Output), int64(row.ImageInput), int64(row.CachedImage), int64(row.Write30m), int64(row.Write12h), row.LongContext}
	}
	return nil
}

func loadPriceTable(configPath string) (priceTable, error) {
	prices := make(priceTable)
	if err := prices.overlay(builtinPrices); err != nil {
		return nil, fmt.Errorf("built-in model_prices.json: %w", err)
	}
	if configPath == "" {
		return prices, nil
	}
	path := filepath.Join(filepath.Dir(configPath), "model_prices.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return prices, nil
	}
	if err != nil {
		return nil, err
	}
	if err := prices.overlay(data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return prices, nil
}
