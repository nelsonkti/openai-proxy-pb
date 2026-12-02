package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"openai-proxy/internal/config"
	"openai-proxy/internal/proxy"
)

type errorEvent struct {
	KeyID     int       `json:"key_id,omitempty"`
	KeyName   string    `json:"key_name,omitempty"`
	Model     string    `json:"model,omitempty"`
	At        time.Time `json:"at"`
	RequestID string    `json:"request_id,omitempty"`
	Method    string    `json:"method,omitempty"`
	Path      string    `json:"path,omitempty"`
	Status    int       `json:"status,omitempty"`
	Message   string    `json:"message"`
	Hint      string    `json:"hint,omitempty"`
}

const adminSessionCookie = "openai_proxy_admin"

type adminSessionStore struct {
	mu      sync.Mutex
	tokens  map[string]time.Time
	expires time.Duration
}

func newAdminSessionStore() *adminSessionStore {
	return &adminSessionStore{tokens: make(map[string]time.Time), expires: 12 * time.Hour}
}

func (s *adminSessionStore) create() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(random[:])
	s.mu.Lock()
	s.tokens[token] = time.Now().Add(s.expires)
	s.mu.Unlock()
	return token, nil
}

func (s *adminSessionStore) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, ok := s.tokens[token]
	if !ok {
		return false
	}
	if time.Now().After(expires) {
		delete(s.tokens, token)
		return false
	}
	return true
}

func (s *adminSessionStore) revoke(token string) {
	s.mu.Lock()
	delete(s.tokens, token)
	s.mu.Unlock()
}

func (s *Server) recordError(event errorEvent) {
	cfg := s.configSnapshot()
	event.At = nowInBeijing()
	clean := func(value string) string { return sanitizeLogText(value, cfg) }
	event.Message = clean(event.Message)
	if len(event.Message) > 4096 {
		event.Message = strings.ToValidUTF8(event.Message[:4096], "") + "…"
	}
	event.KeyName = clean(event.KeyName)
	event.Model = clean(event.Model)
	event.Path = clean(event.Path)
	if err := s.usage.appendError(event); err != nil {
		s.logger.Error("persist error record failed", "request_id", event.RequestID, "key_id", event.KeyID, "error", err)
	}
}

func (s *Server) sanitizeMessage(message string) string {
	return sanitizeLogText(message, s.configSnapshot())
}

func sanitizeLogText(message string, cfg config.Config) string {
	for _, key := range cfg.Keys {
		for _, secret := range []string{key.Key, key.UpstreamKey} {
			secret = strings.TrimSpace(secret)
			if secret != "" {
				message = strings.ReplaceAll(message, secret, proxy.MaskSecret(secret))
			}
		}
	}
	for _, secret := range []string{cfg.Admin.APIKey, cfg.ProjectKey, cfg.OpenAIAdminAPIKey} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, proxy.MaskSecret(secret))
		}
	}
	return message
}

func (s *Server) isAdminPath(path string) bool {
	pathPrefix := s.configSnapshot().Admin.Path
	return path == pathPrefix || strings.HasPrefix(path, pathPrefix+"/")
}

func (s *Server) handleAdmin(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	adminPath := s.configSnapshot().Admin.Path
	relative := strings.TrimPrefix(request.URL.Path, adminPath)
	if relative == "" || relative == "/" {
		if request.Method != http.MethodGet {
			writeAPIError(writer, http.StatusMethodNotAllowed, "invalid_request_error", "HTTP method is not supported", nil)
			return
		}
		if !s.authorizeAdmin(request) {
			s.writeAdminLoginPage(writer, "")
			return
		}
		s.writeAdminPage(writer)
		return
	}
	if relative == "/logs" && request.Method == http.MethodGet {
		if !s.authorizeAdmin(request) {
			s.writeAdminLoginPage(writer, "/logs")
			return
		}
		s.writeAdminLogsPage(writer)
		return
	}
	if relative == "/usage" && request.Method == http.MethodGet {
		if !s.authorizeAdmin(request) {
			s.writeAdminLoginPage(writer, "/usage")
			return
		}
		s.writeAdminUsagePage(writer)
		return
	}
	if relative == "/api/login" && request.Method == http.MethodPost {
		s.handleAdminLogin(writer, request)
		return
	}
	if relative == "/api/logout" && request.Method == http.MethodPost {
		s.handleAdminLogout(writer, request)
		return
	}
	if !s.authorizeAdmin(request) {
		writeAPIError(writer, http.StatusUnauthorized, "invalid_api_key", "Invalid admin API key", nil)
		return
	}
	switch {
	case relative == "/api/status" && request.Method == http.MethodGet:
		s.writeAdminStatus(writer)
	case relative == "/api/usage" && request.Method == http.MethodGet:
		s.writeAdminUsage(writer)
	case relative == "/api/usage/requests/page" && request.Method == http.MethodGet:
		s.writeLedgerPage(writer, request)
	case relative == "/api/usage/requests" && request.Method == http.MethodGet:
		var before int64
		if cursor := request.URL.Query().Get("before"); cursor != "" {
			value, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil || value <= 0 {
				writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "invalid request cursor", nil)
				return
			}
			before = value
		}
		entries, err := s.usage.recentRequests(before)
		if err != nil {
			s.usageDBError(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"requests": entries})
	case relative == "/api/logs" && request.Method == http.MethodGet:
		events, err := s.usage.listErrors()
		if err != nil {
			s.usageDBError(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, events)
	case relative == "/api/usage/reset" && request.Method == http.MethodPost:
		var payload struct {
			KeyIDs []int `json:"key_ids"`
		}
		if request.Body != nil {
			if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil && err != io.EOF {
				writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid usage reset request", nil)
				return
			}
		}
		ids := uniqueKeyIDs(payload.KeyIDs)
		cfg := s.configSnapshot()
		known := make(map[int]struct{}, len(cfg.Keys))
		for _, key := range cfg.Keys {
			known[key.ID] = struct{}{}
		}
		resetIDs := make([]int, 0, len(ids))
		missingIDs := make([]int, 0)
		for _, id := range ids {
			if _, ok := known[id]; ok {
				resetIDs = append(resetIDs, id)
			} else {
				missingIDs = append(missingIDs, id)
			}
		}
		targetIDs := resetIDs
		if len(ids) == 0 {
			targetIDs = nil
		}
		if err := s.usage.resetKeys(targetIDs); err != nil {
			s.usageDBError(writer, err)
			return
		}
		s.writeWithUsage(writer, map[string]any{"ok": true, "reset_ids": resetIDs, "missing_ids": missingIDs})
	case relative == "/api/usage/sync" && request.Method == http.MethodPost:
		if err := s.syncOfficialCosts(request.Context(), request.URL.Query().Get("auto") == "1"); err != nil {
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", err.Error(), nil)
			return
		}
		s.writeWithUsage(writer, map[string]any{"ok": true})
	case relative == "/api/keys" && request.Method == http.MethodPost:
		s.handleAdminKeyCreate(writer, request)
	case relative == "/api/settings" && request.Method == http.MethodPut:
		s.handleAdminSettingsUpdate(writer, request)
	case relative == "/api/keys/batch/action" && request.Method == http.MethodPost:
		s.handleAdminKeyBatchAction(writer, request)
	case relative == "/api/keys/batch/test" && request.Method == http.MethodPost:
		s.handleAdminKeyBatchTest(writer, request)
	case strings.HasPrefix(relative, "/api/keys/") && strings.HasSuffix(relative, "/proxy") && request.Method == http.MethodGet:
		s.writeAdminKeyProxy(writer, strings.TrimSuffix(strings.TrimPrefix(relative, "/api/keys/"), "/proxy"))
	case strings.HasPrefix(relative, "/api/keys/") && strings.HasSuffix(relative, "/models") && request.Method == http.MethodGet:
		s.handleAdminKeyModels(writer, strings.TrimSuffix(strings.TrimPrefix(relative, "/api/keys/"), "/models"), request)
	case strings.HasPrefix(relative, "/api/keys/") && request.Method == http.MethodPut:
		s.handleAdminKeyUpdate(writer, strings.TrimPrefix(relative, "/api/keys/"), request)
	case strings.HasPrefix(relative, "/api/keys/") && request.Method == http.MethodDelete:
		s.handleAdminKeyDelete(writer, strings.TrimPrefix(relative, "/api/keys/"))
	case strings.HasPrefix(relative, "/api/keys/") && request.Method == http.MethodPost:
		value := strings.TrimPrefix(relative, "/api/keys/")
		if strings.HasSuffix(value, "/test") {
			s.handleAdminKeyTest(writer, strings.TrimSuffix(value, "/test"), request)
			return
		}
		s.handleAdminKeyAction(writer, value)
	default:
		writeAPIError(writer, http.StatusNotFound, "not_found", "Admin endpoint not found", nil)
	}
}

func (s *Server) authorizeAdmin(request *http.Request) bool {
	cfg := s.configSnapshot()
	provided := strings.TrimSpace(request.Header.Get("X-Admin-Key"))
	if provided == "" {
		value := strings.TrimSpace(request.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(value), "bearer ") {
			provided = strings.TrimSpace(value[7:])
		}
	}
	if provided == "" || cfg.Admin.APIKey == "" {
		if s.sessions == nil {
			return false
		}
		cookie, err := request.Cookie(adminSessionCookie)
		return err == nil && s.sessions.valid(cookie.Value)
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(cfg.Admin.APIKey)) == 1
}

func (s *Server) handleAdminLogin(writer http.ResponseWriter, request *http.Request) {
	cfg := s.configSnapshot()
	var payload struct {
		APIKey string `json:"api_key"`
	}
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid login request", nil)
		return
	}
	if cfg.Admin.APIKey == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(payload.APIKey)), []byte(cfg.Admin.APIKey)) != 1 {
		writeAPIError(writer, http.StatusUnauthorized, "invalid_api_key", "Invalid admin API key", nil)
		return
	}
	token, err := s.sessions.create()
	if err != nil {
		writeAPIError(writer, http.StatusInternalServerError, "internal_server_error", "Unable to create admin session", nil)
		return
	}
	http.SetCookie(writer, &http.Cookie{Name: adminSessionCookie, Value: token, Path: cfg.Admin.Path, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(s.sessions.expires.Seconds())})
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminLogout(writer http.ResponseWriter, request *http.Request) {
	if cookie, err := request.Cookie(adminSessionCookie); err == nil && s.sessions != nil {
		s.sessions.revoke(cookie.Value)
	}
	http.SetCookie(writer, &http.Cookie{Name: adminSessionCookie, Value: "", Path: s.configSnapshot().Admin.Path, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) writeAdminStatus(writer http.ResponseWriter) {
	cfg := s.configSnapshot()
	s.configMu.RLock()
	pools := append([]*proxy.Pool(nil), s.pools...)
	s.configMu.RUnlock()
	statuses := make([]proxy.KeyStatus, 0)
	for _, pool := range pools {
		statuses = append(statuses, pool.Statuses()...)
	}
	var count int
	if err := s.usage.db.QueryRow(`SELECT COUNT(*) FROM error_log`).Scan(&count); err != nil {
		s.usageDBError(writer, err)
		return
	}
	s.writeWithUsage(writer, map[string]any{
		"client_key":   proxy.MaskSecret(cfg.ProjectKey),
		"key_strategy": cfg.KeyStrategy,
		"test_model":   cfg.Admin.TestModel,
		"keys":         statuses,
		"error_count":  count,
	})
}

func (s *Server) writeAdminUsage(writer http.ResponseWriter) {
	cfg := s.configSnapshot()
	s.configMu.RLock()
	pools := append([]*proxy.Pool(nil), s.pools...)
	s.configMu.RUnlock()
	statuses := make([]proxy.KeyStatus, 0)
	for _, pool := range pools {
		statuses = append(statuses, pool.Statuses()...)
	}
	s.writeWithUsage(writer, map[string]any{
		"timezone":                       "Asia/Shanghai",
		"official_cost_configured":       officialCostsAdminKey(cfg.OpenAIAdminAPIKey) != "",
		"model_rates_nano_usd_per_token": s.usage.prices,
		"keys":                           statuses,
		"currency":                       "USD",
		"config":                         len(cfg.Keys),
	})
}

func (s *Server) writeWithUsage(writer http.ResponseWriter, data map[string]any) {
	usage, err := s.usage.snapshot()
	if err != nil {
		s.usageDBError(writer, err)
		return
	}
	data["usage"] = usage
	writeJSON(writer, http.StatusOK, data)
}

func (s *Server) usageDBError(writer http.ResponseWriter, err error) {
	s.logger.Error("usage database failed", "error", err)
	writeAPIError(writer, http.StatusInternalServerError, "internal_server_error", "Unable to access local usage database", nil)
}

type adminKeyPayload struct {
	Name          string   `json:"name"`
	OpenAIKeyID   string   `json:"openai_key_id"`
	UsageResetDay int      `json:"usage_reset_day"`
	Models        []string `json:"models"`
	UpstreamKey   string   `json:"upstream_key"`
	proxyEditor
	Weight       int   `json:"weight"`
	ProxyChanged bool  `json:"proxy_changed"`
	Enabled      *bool `json:"enabled"`
}

func (s *Server) handleAdminSettingsUpdate(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		KeyStrategy string `json:"key_strategy"`
		TestModel   string `json:"test_model"`
	}
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid settings request", nil)
		return
	}
	if err := s.updateConfig(func(cfg *config.Config) error {
		cfg.KeyStrategy = strings.TrimSpace(payload.KeyStrategy)
		if strings.TrimSpace(payload.TestModel) != "" {
			cfg.Admin.TestModel = strings.TrimSpace(payload.TestModel)
		}
		return nil
	}); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

type adminKeyBatchActionPayload struct {
	IDs    []int  `json:"ids"`
	Action string `json:"action"`
}

func (s *Server) handleAdminKeyBatchAction(writer http.ResponseWriter, request *http.Request) {
	var payload adminKeyBatchActionPayload
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid batch action request", nil)
		return
	}
	if payload.Action != "enable" && payload.Action != "disable" {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "action must be enable or disable", nil)
		return
	}
	ids := uniqueKeyIDs(payload.IDs)
	if len(ids) == 0 {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "ids must contain at least one key ID", nil)
		return
	}
	updated := make([]int, 0, len(ids))
	missing := make([]int, 0)
	if err := s.updateConfig(func(cfg *config.Config) error {
		for _, id := range ids {
			found := false
			for index := range cfg.Keys {
				if cfg.Keys[index].ID == id {
					cfg.Keys[index].Disabled = payload.Action == "disable"
					found = true
					break
				}
			}
			if found {
				updated = append(updated, id)
			} else {
				missing = append(missing, id)
			}
		}
		return nil
	}); err != nil {
		writeAPIError(writer, http.StatusInternalServerError, "internal_server_error", err.Error(), nil)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "updated_ids": updated, "missing_ids": missing})
}

type adminKeyBatchTestPayload struct {
	IDs   []int  `json:"ids"`
	Model string `json:"model"`
}

func (s *Server) handleAdminKeyBatchTest(writer http.ResponseWriter, request *http.Request) {
	var payload adminKeyBatchTestPayload
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid batch test request", nil)
		return
	}
	ids := uniqueKeyIDs(payload.IDs)
	if len(ids) == 0 {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "ids must contain at least one key ID", nil)
		return
	}
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		model = s.configSnapshot().Admin.TestModel
	}
	results := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		result, found, err := s.testAdminKey(request.Context(), id, model, "visibility", "")
		if err != nil {
			writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
			return
		}
		if !found {
			results = append(results, map[string]any{"id": id, "ok": false, "model": model, "error": "Key ID not found"})
			continue
		}
		results = append(results, result)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "model": model, "results": results})
}

func uniqueKeyIDs(ids []int) []int {
	seen := make(map[int]struct{}, len(ids))
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	return result
}

func (s *Server) handleAdminKeyCreate(writer http.ResponseWriter, request *http.Request) {
	var payload adminKeyPayload
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key request", nil)
		return
	}
	if strings.TrimSpace(payload.UpstreamKey) == "" {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "upstream_key is required", nil)
		return
	}
	err := s.updateConfig(func(cfg *config.Config) error {
		cfg.Keys = append(cfg.Keys, config.KeyConfig{
			Name:          strings.TrimSpace(payload.Name),
			OpenAIKeyID:   strings.TrimSpace(payload.OpenAIKeyID),
			UsageResetDay: payload.UsageResetDay,
			Models:        append([]string(nil), payload.Models...),
			UpstreamKey:   strings.TrimSpace(payload.UpstreamKey),
			Proxy:         strings.TrimSpace(payload.Proxy),
			Proxies:       append([]string(nil), payload.Proxies...),
			Strategy:      strings.TrimSpace(payload.Strategy),
			Weight:        payload.Weight,
			Disabled:      payload.Enabled != nil && !*payload.Enabled,
		})
		return nil
	})
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) handleAdminKeyUpdate(writer http.ResponseWriter, value string, request *http.Request) {
	id, err := strconv.Atoi(strings.Trim(value, "/"))
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}
	var payload adminKeyPayload
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key request", nil)
		return
	}
	found := false
	err = s.updateConfig(func(cfg *config.Config) error {
		for index := range cfg.Keys {
			if cfg.Keys[index].ID != id {
				continue
			}
			cfg.Keys[index].Name = strings.TrimSpace(payload.Name)
			cfg.Keys[index].OpenAIKeyID = strings.TrimSpace(payload.OpenAIKeyID)
			if payload.UsageResetDay > 0 {
				cfg.Keys[index].UsageResetDay = payload.UsageResetDay
			}
			if payload.Models != nil {
				cfg.Keys[index].Models = append([]string(nil), payload.Models...)
			}
			if strings.TrimSpace(payload.UpstreamKey) != "" {
				cfg.Keys[index].UpstreamKey = strings.TrimSpace(payload.UpstreamKey)
			}
			if payload.ProxyChanged {
				if err := payload.proxyEditor.apply(&cfg.Keys[index]); err != nil {
					return err
				}
			}
			if payload.Weight > 0 {
				cfg.Keys[index].Weight = payload.Weight
			}
			if payload.Enabled != nil {
				cfg.Keys[index].Disabled = !*payload.Enabled
			}
			found = true
			return nil
		}
		return nil
	})
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return
	}
	if !found {
		writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found", nil)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminKeyDelete(writer http.ResponseWriter, value string) {
	id, err := strconv.Atoi(strings.Trim(value, "/"))
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}
	found := false
	err = s.updateConfig(func(cfg *config.Config) error {
		filtered := cfg.Keys[:0]
		for _, key := range cfg.Keys {
			if key.ID == id {
				found = true
				continue
			}
			filtered = append(filtered, key)
		}
		cfg.Keys = filtered
		return nil
	})
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return
	}
	if !found {
		writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found", nil)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminKeyAction(writer http.ResponseWriter, value string) {
	parts := strings.Split(strings.Trim(value, "/"), "/")
	if len(parts) != 2 {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Expected /api/keys/{id}/{enable|disable}", nil)
		return
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}
	if parts[1] != "enable" && parts[1] != "disable" {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Unsupported key action", nil)
		return
	}
	found := false
	err = s.updateConfig(func(cfg *config.Config) error {
		for index := range cfg.Keys {
			if cfg.Keys[index].ID == id {
				cfg.Keys[index].Disabled = parts[1] == "disable"
				found = true
				break
			}
		}
		return nil
	})
	if err != nil {
		writeAPIError(writer, http.StatusInternalServerError, "internal_server_error", err.Error(), nil)
		return
	}
	if !found {
		writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found or already in requested state", nil)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminKeyTest(writer http.ResponseWriter, value string, request *http.Request) {
	id, err := strconv.Atoi(strings.Trim(value, "/"))
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}
	var payload struct {
		Model string `json:"model"`
		Mode  string `json:"mode"`
	}
	if err := json.NewDecoder(io.LimitReader(request.Body, 64*1024)).Decode(&payload); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid test request", nil)
		return
	}
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		model = s.configSnapshot().Admin.TestModel
	}
	if payload.Mode == "" {
		payload.Mode = "visibility"
	}
	if payload.Mode != "visibility" && payload.Mode != "responses" {
		writeAPIError(writer, 400, "invalid_request_error", "invalid test mode", nil)
		return
	}
	result, found, testErr := s.testAdminKey(request.Context(), id, model, payload.Mode, writer.Header().Get("X-Request-ID"))
	if testErr != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", testErr.Error(), nil)
		return
	}
	if !found {
		writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found", nil)
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func (s *Server) handleAdminKeyModels(writer http.ResponseWriter, value string, request *http.Request) {
	id, err := strconv.Atoi(strings.Trim(value, "/"))
	if err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}

	s.configMu.RLock()
	pools := append([]*proxy.Pool(nil), s.pools...)
	s.configMu.RUnlock()
	for _, pool := range pools {
		response, found, fetchErr := pool.Models(request.Context(), id)
		if !found {
			continue
		}
		if fetchErr != nil {
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", fetchErr.Error(), nil)
			return
		}
		if response == nil {
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", "Upstream returned an empty response", nil)
			return
		}
		defer response.Body.Close()
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if readErr != nil {
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", "Failed to read upstream model list", nil)
			return
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			message := s.sanitizeMessage(strings.TrimSpace(string(body)))
			if len(message) > 1000 {
				message = message[:1000]
			}
			if message == "" {
				message = fmt.Sprintf("Upstream returned HTTP %d", response.StatusCode)
			}
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", message, map[string]any{"upstream_status": response.StatusCode})
			return
		}
		var payload struct {
			Data []struct {
				ID      string `json:"id"`
				OwnedBy string `json:"owned_by,omitempty"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(writer, http.StatusBadGateway, "upstream_error", "Invalid model list returned by upstream", nil)
			return
		}
		models := make([]map[string]string, 0, len(payload.Data))
		seen := make(map[string]struct{}, len(payload.Data))
		for _, model := range payload.Data {
			modelID := strings.TrimSpace(model.ID)
			if modelID == "" {
				continue
			}
			if _, exists := seen[modelID]; exists {
				continue
			}
			seen[modelID] = struct{}{}
			models = append(models, map[string]string{"id": modelID, "owned_by": strings.TrimSpace(model.OwnedBy)})
		}
		sort.Slice(models, func(left, right int) bool { return models[left]["id"] < models[right]["id"] })
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "models": models})
		return
	}
	writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found", nil)
}

func (s *Server) testAdminKey(ctx context.Context, id int, model, mode, requestID string) (map[string]any, bool, error) {
	if model == "" || strings.ContainsAny(model, "/?#") {
		return nil, false, fmt.Errorf("invalid model name")
	}
	if requestID == "" {
		requestID = s.requestID()
	}
	s.configMu.RLock()
	pools := append([]*proxy.Pool(nil), s.pools...)
	s.configMu.RUnlock()
	for _, pool := range pools {
		probe, method, path := pool.Test, http.MethodGet, "/v1/models/"+model
		if mode == "responses" {
			probe, method, path = pool.TestResponses, http.MethodPost, "/v1/responses"
		}
		response, found, testErr := probe(ctx, id, model)
		if !found {
			continue
		}
		logFailure := func(status int, reason string) {
			s.recordError(errorEvent{RequestID: requestID, KeyID: id, KeyName: pool.KeyName(id), Model: model, Method: method, Path: path, Status: status, Message: "admin key test: " + reason})
		}
		if testErr != nil {
			logFailure(502, testErr.Error())
			return nil, true, fmt.Errorf("%s", s.sanitizeMessage(testErr.Error()))
		}
		defer response.Body.Close()
		var bodyReader io.Reader = response.Body
		var capture *usageCapture
		if mode == "responses" {
			capture = &usageCapture{billing: billingRequest{ID: requestID, RequestedModel: model, Model: model, Status: response.StatusCode}}
			if response.StatusCode < 300 {
				bodyReader = io.TeeReader(bodyReader, capture)
			}
			defer s.recordBilling(ctx, id, capture)
		}
		body, readErr := io.ReadAll(io.LimitReader(bodyReader, 1<<20))
		if readErr != nil {
			if capture != nil {
				capture.billing.Failed = true
			}
			logFailure(502, readErr.Error())
			return nil, true, fmt.Errorf("failed to read probe response")
		}
		message := s.sanitizeMessage(strings.TrimSpace(string(body)))
		if len(message) > 1000 {
			message = message[:1000]
		}
		success := response.StatusCode >= 200 && response.StatusCode < 300
		if mode == "responses" && success {
			var reply responsesResult
			if json.Unmarshal(body, &reply) != nil || reply.ID == "" {
				success = false
				message = "无效的 Responses 响应"
			} else {
				switch reply.Status {
				case "completed":
					message = "上游已完成测试请求"
				case "incomplete":
					success = reply.Incomplete.Reason == "max_output_tokens"
					message = "上游未完成输出：" + reply.Incomplete.Reason
				default:
					success = false
					message = "上游生成状态：" + reply.Status
					if reply.Error != nil {
						message = s.sanitizeMessage(reply.Error.Message)
					}
				}
			}
		}
		if !success {
			if capture != nil {
				capture.billing.Failed = true
			}
			logFailure(response.StatusCode, message)
			if hint := upstreamErrorHint(string(body)); hint != "" {
				message = hint
			}
		}
		return map[string]any{"id": id, "ok": success, "status": response.StatusCode, "model": model, "mode": mode, "request_id": requestID, "response": message}, true, nil
	}
	return nil, false, nil
}

func (s *Server) writeAdminPage(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, adminPageNew)
}

func (s *Server) writeAdminLogsPage(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, adminLogsPage)
}

func (s *Server) writeAdminUsagePage(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, adminUsagePage)
}

func responseErrorDetails(response *http.Response) string {
	if response == nil {
		return "upstream error"
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), response.Body), response.Body}
	if err != nil {
		return fmt.Sprintf("upstream status %d", response.StatusCode)
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && (payload.Error.Code != "" || payload.Error.Message != "") {
		return strings.TrimSpace(strings.Join([]string{payload.Error.Code, payload.Error.Message}, ": "))
	}
	if raw := strings.TrimSpace(string(body)); upstreamErrorHint(raw) != "" {
		return raw
	}
	return fmt.Sprintf("upstream status %d", response.StatusCode)
}
