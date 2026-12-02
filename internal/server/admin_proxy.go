package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"openai-proxy/internal/config"
)

type proxyEditor struct {
	Strategy string   `json:"strategy"`
	Proxy    string   `json:"proxy"`
	Proxies  []string `json:"proxies"`
}

func proxyEditorFor(key config.KeyConfig) (proxyEditor, map[string]string) {
	retained := make(map[string]string)
	display := func(raw string, slot int) string {
		address, err := url.Parse(raw)
		if err == nil && address.User == nil && (address.EscapedPath() == "" || address.EscapedPath() == "/") && address.RawQuery == "" && address.Fragment == "" {
			return raw
		}
		label := fmt.Sprintf("[保留 #%d:%d]", key.ID, slot)
		if err == nil {
			label += " " + address.Scheme + "://" + address.Host
		}
		retained[label] = raw
		return label
	}
	editor := proxyEditor{Strategy: key.Strategy, Proxy: display(key.Proxy, 0), Proxies: make([]string, len(key.Proxies))}
	for index, raw := range key.Proxies {
		editor.Proxies[index] = display(raw, index+1)
	}
	return editor, retained
}

func (editor proxyEditor) apply(key *config.KeyConfig) error {
	_, retained := proxyEditorFor(*key)
	resolve := func(value string) (string, error) {
		value = strings.TrimSpace(value)
		if !strings.HasPrefix(value, "[") {
			return value, nil
		}
		if raw, ok := retained[value]; ok {
			return raw, nil
		}
		return "", fmt.Errorf("未找到对应的已保存代理，请重新打开编辑窗口或填写完整地址")
	}
	fixed, err := resolve(editor.Proxy)
	if err != nil {
		return err
	}
	pool := make([]string, len(editor.Proxies))
	for index, value := range editor.Proxies {
		if pool[index], err = resolve(value); err != nil {
			return err
		}
	}
	key.Proxy, key.Proxies, key.Strategy = fixed, pool, strings.TrimSpace(editor.Strategy)
	return nil
}

func (s *Server) writeAdminKeyProxy(writer http.ResponseWriter, value string) {
	id, err := strconv.Atoi(value)
	if err != nil || id <= 0 {
		writeAPIError(writer, http.StatusBadRequest, "invalid_request_error", "Invalid key ID", nil)
		return
	}
	for _, key := range s.configSnapshot().Keys {
		if key.ID == id {
			editor, _ := proxyEditorFor(key)
			writeJSON(writer, http.StatusOK, editor)
			return
		}
	}
	writeAPIError(writer, http.StatusNotFound, "not_found", "Key ID not found", nil)
}
