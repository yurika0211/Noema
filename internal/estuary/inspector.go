package estuary

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
)

// Inspector 是仅供开发者访问的 JSON 接口。宿主负责挂到鉴权后的 /v1/inspector/。
// 不接收任意正文追加，不提供跨主体查询，不把召回结果送进模型。
func Inspector(l *Ledger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /records", func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeResult(w, nil, errInvalid)
			return
		}
		for key, vals := range q {
			if len(vals) != 1 || (key != "subject_id" && key != "namespace" && key != "status" && key != "before_event_id") {
				writeResult(w, nil, errInvalid)
				return
			}
		}
		rows, err := l.List(Filter{SubjectID: q.Get("subject_id"), Namespace: q.Get("namespace"), Status: q.Get("status"),
			BeforeID: q.Get("before_event_id"), Limit: 101})
		var before string
		if len(rows) > 100 {
			rows = rows[1:]
			before = rows[0].EventID
		}
		writeResult(w, page{Records: rows, Next: before}, err)
	})
	mux.HandleFunc("POST /search", jsonPost(func(ctx context.Context, in recallRequest) (any, error) {
		if in.Namespace != NamespaceEvent {
			return nil, errInvalid
		}
		hits, err := l.Search(ctx, in.SubjectID, in.Query)
		return map[string][]Hit{"hits": hits}, err
	}))
	mux.HandleFunc("POST /recall", jsonPost(func(_ context.Context, in recallRequest) (any, error) {
		rows, err := l.Recall(in.SubjectID, in.Namespace, in.Query)
		return page{Records: rows}, err
	}))
	mux.HandleFunc("POST /project", jsonPost(func(_ context.Context, in Projection) (any, error) {
		r, err := l.ProjectMemory(in)
		return map[string]Record{"record": r}, err
	}))
	mux.HandleFunc("POST /revise", jsonPost(func(_ context.Context, in RevisionRequest) (any, error) {
		r, err := l.Revise(in)
		return map[string]Record{"record": r}, err
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if l == nil {
			http.Error(w, "ledger unavailable", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type page struct {
	Records []Record `json:"records"`
	Next    string   `json:"next_before_event_id,omitempty"`
}

type recallRequest struct {
	SubjectID string `json:"subject_id"`
	Namespace string `json:"namespace"`
	Query     string `json:"query"`
}

func jsonPost[T any](run func(context.Context, T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		decoder.DisallowUnknownFields()
		var req T
		if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
			writeResult(w, nil, errInvalid)
			return
		}
		out, err := run(r.Context(), req)
		writeResult(w, out, err)
	}
}

func writeResult(w http.ResponseWriter, result any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, errInvalid):
			code = http.StatusBadRequest
		case errors.Is(err, errMissing):
			code = http.StatusNotFound
		case errors.Is(err, errConflict):
			code = http.StatusConflict
		}
		w.WriteHeader(code)
		result = map[string]string{"error": http.StatusText(code)}
	}
	_ = json.NewEncoder(w).Encode(result)
}
