package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"openai-proxy/internal/config"
	"openai-proxy/internal/proxy"
)

type Server struct {
	configMu        sync.RWMutex
	mutationMu      sync.Mutex
	config          config.Config
	routes          map[string]*keyRoute
	pools           []*proxy.Pool
	logger          *slog.Logger
	sessions        *adminSessionStore
	usage           *usageTracker
	costSyncMu      sync.Mutex
	costLastAttempt time.Time
	sequence        atomic.Uint64
}

type keyRoute struct {
	pool *proxy.Pool
}

func New(cfg config.Config, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if err := ensureKeyIDs(&cfg); err != nil {
		return nil, err
	}
	routes, pools, err := buildRoutes(cfg)
	if err != nil {
		return nil, err
	}
	usage, err := newUsageTracker(cfg.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("open usage database: %w", err)
	}
	if err := usage.setResetDays(cfg.Keys); err != nil {
		usage.db.Close()
		return nil, err
	}
	return &Server{config: cfg, routes: routes, pools: pools, logger: logger, sessions: newAdminSessionStore(), usage: usage}, nil
}

func (s *Server) Close() error { return s.usage.db.Close() }

func ensureKeyIDs(cfg *config.Config) error {
	seen := make(map[int]struct{}, len(cfg.Keys))
	next := 1
	for index := range cfg.Keys {
		if cfg.Keys[index].ID == 0 {
			for {
				if _, exists := seen[next]; !exists {
					cfg.Keys[index].ID = next
					break
				}
				next++
			}
		}
		if _, exists := seen[cfg.Keys[index].ID]; exists {
			return fmt.Errorf("duplicate key id %d", cfg.Keys[index].ID)
		}
		seen[cfg.Keys[index].ID] = struct{}{}
		if cfg.Keys[index].ID >= next {
			next = cfg.Keys[index].ID + 1
		}
	}
	return nil
}

func buildRoutes(cfg config.Config) (map[string]*keyRoute, []*proxy.Pool, error) {
	pool, err := proxy.NewPool(cfg.Keys, cfg.Upstream, 1, cfg.KeyStrategy)
	if err != nil {
		return nil, nil, fmt.Errorf("create upstream key pool: %w", err)
	}
	return map[string]*keyRoute{cfg.ProjectKey: {pool: pool}}, []*proxy.Pool{pool}, nil
}

func (s *Server) configSnapshot() config.Config {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	cfg := s.config
	cfg.Keys = append([]config.KeyConfig(nil), s.config.Keys...)
	for index := range cfg.Keys {
		cfg.Keys[index].Proxies = append([]string(nil), cfg.Keys[index].Proxies...)
		cfg.Keys[index].Models = append([]string(nil), cfg.Keys[index].Models...)
	}
	cfg.Upstream.RetryStatusCodes = append([]int(nil), s.config.Upstream.RetryStatusCodes...)
	return cfg
}

func (s *Server) updateConfig(update func(*config.Config) error) error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	cfg := s.configSnapshot()
	if err := update(&cfg); err != nil {
		return err
	}
	return s.commitConfigLocked(cfg)
}

func (s *Server) commitConfigLocked(cfg config.Config) error {
	if err := cfg.SetDefaultsAndValidate(); err != nil {
		return err
	}
	if err := ensureKeyIDs(&cfg); err != nil {
		return err
	}
	routes, pools, err := buildRoutes(cfg)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.SourcePath) != "" {
		if err := cfg.Save(cfg.SourcePath); err != nil {
			return err
		}
	}
	s.configMu.Lock()
	s.config = cfg
	s.routes = routes
	s.pools = pools
	s.configMu.Unlock()
	return s.usage.setResetDays(cfg.Keys)
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.ServeHTTP)
}

func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	responseWriter := &statusWriter{ResponseWriter: writer}
	writer = responseWriter
	requestID := s.requestID()
	writer.Header().Set("X-Request-ID", requestID)
	started := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Error("request panic", "request_id", requestID, "method", request.Method, "path", request.URL.Path, "panic", recovered)
			s.recordError(errorEvent{RequestID: requestID, Method: request.Method, Path: request.URL.Path, Message: "request panic: " + fmt.Sprint(recovered)})
			if !responseWriter.wroteHeaders {
				writeAPIError(writer, http.StatusInternalServerError, "internal_server_error", "Internal server error", nil)
			}
		}
		s.logger.Info("request completed", "request_id", requestID, "method", request.Method, "path", request.URL.Path, "status", responseWriter.status(), "bytes", responseWriter.bytesWritten, "duration", time.Since(started))
	}()

	cfg := s.configSnapshot()
	if cfg.Admin.Enabled && (request.URL.Path == cfg.Admin.Path || strings.HasPrefix(request.URL.Path, cfg.Admin.Path+"/")) {
		s.handleAdmin(writer, request)
		return
	}

	if request.URL.Path == "/healthz" {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if request.URL.Path == "/" {
		writeJSON(writer, http.StatusOK, map[string]string{"service": "openai-proxy", "status": "ok"})
		return
	}
	if !strings.HasPrefix(request.URL.Path, "/v1/") {
		writeAPIError(writer, http.StatusNotFound, "not_found", "only /v1/* endpoints are supported", nil)
		return
	}
	if isUnsupportedDashboardPath(request.URL.Path) {
		writeAPIError(writer, http.StatusNotFound, "unsupported_endpoint", "OpenAI dashboard and billing endpoints are not available through this API proxy; use the admin usage page for usage and billing information", nil)
		return
	}
	if request.Method == http.MethodConnect || request.Method == http.MethodTrace {
		writeAPIError(writer, http.StatusMethodNotAllowed, "invalid_request_error", "HTTP method is not supported", nil)
		return
	}

	key, ok := extractClientKey(request)
	if !ok {
		writeAPIError(writer, http.StatusUnauthorized, "invalid_api_key", "Missing or invalid API key", nil)
		return
	}
	s.configMu.RLock()
	route, ok := s.routes[key]
	chatPath := request.Method == http.MethodPost && strings.TrimSuffix(request.URL.Path, "/") == "/v1/chat/completions"
	bridgeChat := chatPath && s.config.Upstream.ChatProtocol == "responses"
	maxBodyBytes := int64(s.config.Server.MaxBodyBytes)
	s.configMu.RUnlock()
	if !ok {
		writeAPIError(writer, http.StatusUnauthorized, "invalid_api_key", "Incorrect API key provided", nil)
		return
	}

	body, err := readBody(request, maxBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			writeAPIError(writer, http.StatusRequestEntityTooLarge, "invalid_request_error", "Request body is too large", nil)
			return
		}
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Unable to read request body", nil)
		return
	}

	stream := isStreaming(body)
	model, tier := requestModelAndTier(request.URL.Path, body)
	upstreamPath, headers := request.URL.RequestURI(), request.Header
	var includeUsage bool
	if bridgeChat {
		body, includeUsage, err = chatRequest(body)
		if err != nil {
			s.recordError(errorEvent{RequestID: requestID, Model: model, Method: request.Method, Path: request.URL.Path, Status: 400, Message: err.Error()})
			writeAPIError(writer, 400, "invalid_request_error", err.Error(), nil)
			return
		}
		upstreamPath = "/v1/responses"
		if request.URL.RawQuery != "" {
			upstreamPath += "?" + request.URL.RawQuery
		}
		headers = headers.Clone()
		headers.Set("Content-Type", "application/json")
	} else if stream && chatPath {
		body = requestStreamUsage(body)
	}
	var response *http.Response
	var upstreamKeyID int
	if stream {
		response, upstreamKeyID, err = route.pool.ForwardWithoutRetryWithKeyForModel(request.Context(), request.Method, upstreamPath, headers, body, model)
	} else {
		response, upstreamKeyID, err = route.pool.ForwardWithKeyForModel(request.Context(), request.Method, upstreamPath, headers, body, model)
	}
	logFailure := func(status int, message string) {
		s.recordError(errorEvent{RequestID: requestID, KeyID: upstreamKeyID, KeyName: route.pool.KeyName(upstreamKeyID), Model: model, Method: request.Method, Path: request.URL.Path, Status: status, Message: message})
	}
	if err != nil {
		s.logger.Error("upstream request failed", "request_id", requestID, "key_id", upstreamKeyID, "error", s.sanitizeMessage(err.Error()))
		status := http.StatusBadGateway
		if errors.Is(err, proxy.ErrNoActiveKeys) {
			status = http.StatusServiceUnavailable
		}
		if errors.Is(err, proxy.ErrNoCompatibleKeys) {
			status = http.StatusServiceUnavailable
			logFailure(status, err.Error())
			writeAPIError(writer, status, "model_not_supported", "No enabled upstream key supports the requested model", nil)
			return
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(request.Context().Err(), context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		logFailure(status, err.Error())
		writeAPIError(writer, status, "upstream_error", "Unable to reach upstream OpenAI service", nil)
		return
	}
	defer response.Body.Close()
	var errorHint string
	if response.StatusCode >= 400 {
		details := responseErrorDetails(response)
		logFailure(response.StatusCode, details)
		if response.StatusCode == http.StatusBadRequest {
			errorHint = upstreamErrorHint(details)
		}
	}
	copyResponseHeaders(writer.Header(), response.Header)
	var reader io.Reader = response.Body
	eventStream := isEventStream(response.Header.Get("Content-Type"))
	var capture usageCapture
	if upstreamKeyID != 0 {
		capture.stream = eventStream || stream && !strings.Contains(response.Header.Get("Content-Type"), "application/json")
		capture.billing = billingRequest{ID: requestID, RequestedModel: model, Model: model, Status: response.StatusCode, Tier: tier, DirectImage: strings.HasPrefix(request.URL.Path, "/v1/images/")}
		if response.StatusCode < 400 {
			reader = io.TeeReader(reader, &capture)
		}
		defer s.recordBilling(request.Context(), upstreamKeyID, &capture)
	}
	if errorHint != "" {
		for _, header := range []string{"Content-Encoding", "ETag", "Digest", "Content-MD5", "Content-Range"} {
			writer.Header().Del(header)
		}
		writeAPIError(writer, response.StatusCode, "invalid_request_error", errorHint, codexRestrictionCode)
		return
	}
	if bridgeChat && response.StatusCode >= 200 && response.StatusCode < 300 {
		for _, header := range []string{"Content-Encoding", "ETag", "Digest", "Content-MD5"} {
			writer.Header().Del(header)
		}
		if stream != eventStream {
			err = fmt.Errorf("unexpected upstream content type for requested stream mode")
		} else if stream {
			writer.Header().Set("Content-Type", "text/event-stream")
			err = convertChatStream(writer, reader, includeUsage)
		} else {
			var result jsonObject
			result, err = convertChatResult(reader)
			if err == nil {
				writeJSON(writer, response.StatusCode, result)
			}
		}
		if err != nil {
			capture.billing.Failed = true
			if proxy.IsQuotaErrorMessage(err.Error()) {
				route.pool.Disable(upstreamKeyID, err.Error())
			}
			if request.Context().Err() != nil {
				return
			}
			logFailure(502, err.Error())
			if responseWriter.wroteHeaders {
				_ = chatEvent(writer, jsonObject{"error": jsonObject{"type": "upstream_error", "message": err.Error()}})
			} else {
				capture.billing.Status = http.StatusBadGateway
				writeAPIError(writer, 502, "upstream_error", err.Error(), nil)
			}
		}
		return
	}
	writer.WriteHeader(response.StatusCode)
	if stream || eventStream {
		err = flushResponse(writer, reader)
	} else {
		_, err = io.Copy(writer, reader)
	}
	if err != nil {
		capture.billing.Failed = true
		if request.Context().Err() != nil {
			s.logger.Warn("client disconnected while copying response", "request_id", requestID, "error", request.Context().Err())
		} else {
			s.logger.Warn("response copy failed", "request_id", requestID, "error", err)
		}
	}
}

func (s *Server) recordBilling(ctx context.Context, keyID int, capture *usageCapture) {
	request, usage := capture.billing, capture.usage
	quote, err := s.usage.record(keyID, usage, request)
	if err != nil {
		s.logger.Error("record usage failed", "key_id", keyID, "request_id", request.ID, "error", err)
		return
	}
	var amount slog.Attr
	if quote.amount != nil {
		amount = slog.Int64("estimated_nano_usd", *quote.amount)
	}
	s.logger.LogAttrs(ctx, slog.LevelInfo, "request billing recorded",
		slog.String("request_id", request.ID), slog.Int("key_id", keyID), slog.String("model", request.Model),
		slog.String("service_tier", request.Tier), slog.Int("http_status", request.Status),
		slog.Int64("prompt_tokens", usage.PromptTokens), slog.Int64("cached_tokens", request.Details.Cached),
		slog.Int64("completion_tokens", usage.CompletionTokens), slog.Int64("total_tokens", usage.TotalTokens),
		slog.String("pricing_status", quote.reason), amount)
}

func requestModelAndTier(path string, body []byte) (string, string) {
	if strings.HasPrefix(path, "/v1/models/") {
		model := strings.TrimPrefix(path, "/v1/models/")
		if decoded, err := url.PathUnescape(model); err == nil {
			return strings.TrimSpace(decoded), ""
		}
	}
	var payload struct {
		Model string `json:"model"`
		Tier  string `json:"service_tier"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return "", ""
	}
	return strings.TrimSpace(payload.Model), strings.TrimSpace(payload.Tier)
}

func isUnsupportedDashboardPath(path string) bool {
	return path == "/v1/dashboard" || strings.HasPrefix(path, "/v1/dashboard/")
}

var errBodyTooLarge = errors.New("request body too large")

func readBody(request *http.Request, limit int64) ([]byte, error) {
	if request.Body == nil {
		return nil, nil
	}
	if limit <= 0 {
		return io.ReadAll(request.Body)
	}
	limited := io.LimitReader(request.Body, limit+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errBodyTooLarge
	}
	return body, nil
}

func extractClientKey(request *http.Request) (string, bool) {
	value := strings.TrimSpace(request.Header.Get("Authorization"))
	if len(value) >= len("Bearer ") && strings.EqualFold(value[:len("Bearer ")], "Bearer ") {
		key := strings.TrimSpace(value[len("Bearer "):])
		return key, key != ""
	}
	key := strings.TrimSpace(request.Header.Get("X-API-Key"))
	if key == "" {
		key = strings.TrimSpace(request.Header.Get("api-key"))
	}
	return key, key != ""
}

func isStreaming(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var payload struct {
		Stream bool `json:"stream"`
	}
	return json.Unmarshal(body, &payload) == nil && payload.Stream
}

func copyResponseHeaders(destination, source http.Header) {
	for key, values := range source {
		if isHopByHopHeader(key) || strings.EqualFold(key, "Content-Length") {
			continue
		}
		for _, value := range values {
			destination.Add(key, value)
		}
	}
}

func isHopByHopHeader(header string) bool {
	switch strings.ToLower(header) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func flushResponse(writer http.ResponseWriter, reader io.Reader) error {
	flusher, canFlush := writer.(http.Flusher)
	buffer := make([]byte, 32*1024)
	for {
		count, err := reader.Read(buffer)
		if count > 0 {
			if _, writeErr := writer.Write(buffer[:count]); writeErr != nil {
				return writeErr
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type statusWriter struct {
	http.ResponseWriter
	statusCode   int
	bytesWritten int64
	wroteHeaders bool
}

func (w *statusWriter) WriteHeader(statusCode int) {
	if w.wroteHeaders {
		return
	}
	w.statusCode = statusCode
	w.wroteHeaders = true
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if !w.wroteHeaders {
		w.WriteHeader(http.StatusOK)
	}
	count, err := w.ResponseWriter.Write(data)
	w.bytesWritten += int64(count)
	return count, err
}

func (w *statusWriter) Flush() {
	if !w.wroteHeaders {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *statusWriter) status() int {
	if w.statusCode == 0 {
		return http.StatusOK
	}
	return w.statusCode
}

func writeAPIError(writer http.ResponseWriter, status int, errorType, message string, code any) {
	payload := map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errorType,
			"param":   nil,
			"code":    code,
		},
	}
	writeJSON(writer, status, payload)
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func (s *Server) requestID() string {
	var randomPart [8]byte
	if _, err := rand.Read(randomPart[:]); err == nil {
		return hex.EncodeToString(randomPart[:])
	}
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), s.sequence.Add(1))
}

func maskKey(key string) string {
	if len(key) <= 8 {
		return "***"
	}
	return key[:4] + "..." + key[len(key)-4:]
}
