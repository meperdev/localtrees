package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteErrCarriesCodeAndStatus(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"invalid_arguments", errorf(CodeInvalidArguments, "bad args"), http.StatusBadRequest, CodeInvalidArguments},
		{"invalid_path", errorf(CodeInvalidPath, "bad path"), http.StatusBadRequest, CodeInvalidPath},
		{"config_invalid", errorf(CodeConfigInvalid, "bad config"), http.StatusUnprocessableEntity, CodeConfigInvalid},
		{"not_in_project", errorf(CodeNotInProject, "outside"), http.StatusNotFound, CodeNotInProject},
		{"ambiguous_project", errorf(CodeAmbiguousProject, "two"), http.StatusConflict, CodeAmbiguousProject},
		{"unknown_service", errorf(CodeUnknownService, "nope"), http.StatusNotFound, CodeUnknownService},
		{"service_not_running", errorf(CodeServiceNotRunning, "down"), http.StatusNotFound, CodeServiceNotRunning},
		{"unknown_task", errorf(CodeUnknownTask, "nope"), http.StatusNotFound, CodeUnknownTask},
		{"unknown_job", errorf(CodeUnknownJob, "nope"), http.StatusNotFound, CodeUnknownJob},
		{"start_failed", errorf(CodeStartFailed, "boom"), http.StatusInternalServerError, CodeStartFailed},
		{"internal", errorf(CodeInternal, "boom"), http.StatusInternalServerError, CodeInternal},
		{"plain_error", errors.New("boom"), http.StatusInternalServerError, CodeInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeErr(rec, tt.err)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			var body struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", body.Code, tt.wantCode)
			}
			if body.Error == "" {
				t.Error("error message is empty")
			}
		})
	}
}

// decodeAPIError reads the coded error body of a failed API response.
func decodeAPIError(t *testing.T, res *http.Response) (int, string) {
	t.Helper()
	defer res.Body.Close()
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Error == "" {
		t.Error("error message is empty")
	}
	return res.StatusCode, body.Code
}

func TestAPIResolveNotInProjectHasCode(t *testing.T) {
	proj := t.TempDir()
	cfg := writeConfig(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + proj + `"}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	outside := t.TempDir()
	res, err := http.Get(srv.URL + "/api/resolve?path=" + url.QueryEscape(outside))
	if err != nil {
		t.Fatalf("GET /api/resolve: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
	if code != CodeNotInProject {
		t.Errorf("code = %q, want %q", code, CodeNotInProject)
	}
}

func TestAPIRelativePathHasCode(t *testing.T) {
	d := New(t.TempDir(), 80, t.TempDir())
	t.Cleanup(d.Close)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := http.Get(srv.URL + "/api/resolve?path=" + url.QueryEscape("relative/path"))
	if err != nil {
		t.Fatalf("GET /api/resolve: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if code != CodeInvalidPath {
		t.Errorf("code = %q, want %q", code, CodeInvalidPath)
	}
}

func TestAPIUnknownServiceHasCode(t *testing.T) {
	d, proj, _ := newServiceDaemon(t)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	body := `{"path":"` + proj + `","services":["nope"]}`
	res, err := srv.Client().Post(srv.URL+"/api/up", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/up: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
	if code != CodeUnknownService {
		t.Errorf("code = %q, want %q", code, CodeUnknownService)
	}
}

func TestAPIUnknownTaskHasCode(t *testing.T) {
	d, proj := newTaskDaemon(t)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	body := `{"path":"` + proj + `","id":"nope"}`
	res, err := srv.Client().Post(srv.URL+"/api/task", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/task: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
	if code != CodeUnknownTask {
		t.Errorf("code = %q, want %q", code, CodeUnknownTask)
	}
}

func TestAPIUnknownJobHasCode(t *testing.T) {
	d, _ := newTaskDaemon(t)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/api/task/status?job=nope")
	if err != nil {
		t.Fatalf("GET /api/task/status: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
	if code != CodeUnknownJob {
		t.Errorf("code = %q, want %q", code, CodeUnknownJob)
	}
}

func TestAPIMalformedBodyHasCode(t *testing.T) {
	d, _ := newTaskDaemon(t)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := srv.Client().Post(srv.URL+"/api/task", "application/json", strings.NewReader("{"))
	if err != nil {
		t.Fatalf("POST /api/task: %v", err)
	}
	status, code := decodeAPIError(t, res)
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if code != CodeInvalidArguments {
		t.Errorf("code = %q, want %q", code, CodeInvalidArguments)
	}
}

func TestErrorUnwrapKeepsCause(t *testing.T) {
	sentinel := errors.New("connection refused")
	err := errorf(CodeStartFailed, "start failed: %w", sentinel)
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is did not reach the cause through %v", err)
	}
	var coded *Error
	if !errors.As(err, &coded) {
		t.Fatal("errors.As did not find *Error")
	}
	if coded.Code != CodeStartFailed {
		t.Errorf("code = %q, want %q", coded.Code, CodeStartFailed)
	}
}

// TestNoSpanishMessagesUnderInternal keeps the machine contract in English.
// Every package, internal/mcp included, must not build an error message out of
// Spanish text.
func TestNoSpanishMessagesUnderInternal(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	markers := []string{"á", "é", "í", "ó", "ú", "ñ", "¿", "¡", " no existe", "falta", "proyecto", "tarea", "servicio"}

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, "Errorf(") && !strings.Contains(line, "errors.New(") && !strings.Contains(line, "errorf(") {
				continue
			}
			for _, marker := range markers {
				if strings.Contains(line, marker) {
					t.Errorf("%s:%d: non-English error message: %s", path, i+1, strings.TrimSpace(line))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}
