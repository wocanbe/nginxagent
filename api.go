package main

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type api struct {
	sup       *Supervisor
	token     string
	log       *slog.Logger
	startedAt time.Time
}

type agentStatus struct {
	Version       string `json:"version"`
	UptimeSeconds int64  `json:"uptime_seconds"`
}

type statusResponse struct {
	Agent agentStatus `json:"agent"`
	Nginx nginxStatus `json:"nginx"`
}

type actionResponse struct {
	OK     bool   `json:"ok"`
	Action string `json:"action"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

type configTestResponse struct {
	OK        bool      `json:"ok"`
	Output    string    `json:"output"`
	CheckedAt time.Time `json:"checked_at"`
}

func (a *api) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.handleHealth)
	mux.HandleFunc("GET /api/v1/status", a.handleStatus)
	mux.HandleFunc("GET /api/v1/config/test", a.handleConfigTest)
	mux.HandleFunc("POST /api/v1/config/test", a.handleConfigTest)
	mux.HandleFunc("POST /api/v1/reload", a.handleReload)
	mux.HandleFunc("POST /api/v1/restart", a.handleRestart)
	return a.logRequests(a.requireToken(mux))
}

func (a *api) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": agentVersion})
}

func (a *api) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, statusResponse{
		Agent: agentStatus{
			Version:       agentVersion,
			UptimeSeconds: int64(time.Since(a.startedAt).Seconds()),
		},
		Nginx: a.sup.Snapshot(),
	})
}

func (a *api) handleConfigTest(w http.ResponseWriter, r *http.Request) {
	res := a.sup.TestConfig(r.Context())
	code := http.StatusOK
	if !res.OK {
		code = http.StatusUnprocessableEntity
	}
	writeJSON(w, code, configTestResponse{OK: res.OK, Output: res.Output, CheckedAt: res.At})
}

func (a *api) handleReload(w http.ResponseWriter, r *http.Request) {
	out, err := a.sup.Reload(r.Context())
	if err != nil {
		code := http.StatusInternalServerError
		if err == errNotRunning {
			code = http.StatusConflict
		}
		writeJSON(w, code, actionResponse{OK: false, Action: "reload", Output: out, Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, actionResponse{OK: true, Action: "reload", Output: out})
}

func (a *api) handleRestart(w http.ResponseWriter, r *http.Request) {
	out, err := a.sup.Restart()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, actionResponse{OK: false, Action: "restart", Output: out, Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, actionResponse{OK: true, Action: "restart", Output: out})
}

// requireToken 校验 Authorization: Bearer <token>、X-Nginx-Agent-Token 头，
// 或 ?token= 查询参数（供 nginx-ui 自定义命令这类不方便带引号的场景使用）。
func (a *api) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}

		token := bearerToken(r)
		if token == "" {
			token = r.Header.Get("X-Nginx-Agent-Token")
		}
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(a.token)) != 1 {
			a.log.Warn("鉴权失败", "remote", r.RemoteAddr, "path", r.URL.Path)
			w.Header().Set("WWW-Authenticate", `Bearer realm="nginx-agent"`)
			writeJSON(w, http.StatusUnauthorized, actionResponse{OK: false, Action: "auth", Error: "token 无效或缺失"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

func (a *api) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		a.log.Info("请求",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"remote", r.RemoteAddr,
			"duration", time.Since(start).Round(time.Millisecond),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
