package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

type Check func(context.Context) error

func HTTPCheck(endpoint string) Check {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return errors.New("dependency unavailable")
		}
		return nil
	}
}

func New(assets fs.FS, checks map[string]Check, register ...func(chi.Router)) http.Handler {
	router := chi.NewRouter()
	router.Get("/healthz", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = writer.Write([]byte("ok\n"))
	})
	router.Get("/api/v1/status", func(writer http.ResponseWriter, request *http.Request) {
		components := make(map[string]string, len(checks))
		ready := true
		for name, check := range checks {
			state := "unconfigured"
			if check != nil {
				ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
				err := check(ctx)
				cancel()
				state = "ready"
				if err != nil {
					state = "unavailable"
				}
			}
			components[name] = state
			ready = ready && state == "ready"
		}
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		writer.Header().Set("Cache-Control", "no-store")
		if !ready {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"ready": ready, "components": components})
	})
	files := http.FileServerFS(assets)
	for _, mount := range register {
		mount(router)
	}
	serveIndex := func(writer http.ResponseWriter, request *http.Request) {
		indexBytes, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		writer.Header().Set("Cache-Control", "no-cache")
		_, _ = writer.Write(indexBytes)
	}
	router.Get("/", serveIndex)
	router.Get("/assets/*", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		files.ServeHTTP(writer, request)
	})
	router.NotFound(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			http.NotFound(writer, request)
			return
		}
		cleanPath := strings.TrimPrefix(path.Clean(request.URL.Path), "/")
		if cleanPath == "api" || strings.HasPrefix(cleanPath, "api/") || cleanPath == "open" || strings.HasPrefix(cleanPath, "open/") || cleanPath == "healthz" {
			http.NotFound(writer, request)
			return
		}
		if cleanPath != "" && cleanPath != "." {
			if info, err := fs.Stat(assets, cleanPath); err == nil && !info.IsDir() {
				files.ServeHTTP(writer, request)
				return
			}
		}
		serveIndex(writer, request)
	})
	return router
}
