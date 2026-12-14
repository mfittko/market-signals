package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/memory"
)

func (s *Server) listMemories(w http.ResponseWriter, r *http.Request) {
	list, err := memory.List(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "memories": list.Active, "archivedCount": list.ArchivedCount})
}

// Both memory fields accept positive integers after JavaScript Number conversion.
// Zero also represents missing or invalid values, which both fields reject.
func memoryNumber(value any) int64 {
	if value == true {
		return 1
	}
	for {
		items, ok := value.([]any)
		if !ok {
			break
		}
		if len(items) != 1 {
			return 0
		}
		value = items[0]
	}
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case json.Number:
		n, _ = v.Float64()
	case string:
		x := strings.TrimFunc(v, func(r rune) bool { return r == 0xfeff || (r != 0x85 && unicode.IsSpace(r)) })
		if strings.Contains(x, "_") {
			return 0
		}
		if len(x) > 2 && x[0] == '0' && strings.ContainsRune("bBoOxX", rune(x[1])) {
			i, err := strconv.ParseUint(x, 0, 63)
			if err != nil {
				return 0
			}
			return int64(i)
		}
		if strings.ContainsAny(x, "xX") {
			return 0
		}
		n, _ = strconv.ParseFloat(x, 64)
	}
	if n > 0 && n < 1<<63 && float64(int64(n)) == n {
		return int64(n)
	}
	return 0
}

func (s *Server) writeMemory(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		refuse(http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	var body map[string]any
	if err != nil || json.Unmarshal(raw, &body) != nil {
		refuse(http.StatusBadRequest, "invalid JSON")
		return
	}
	ctx, d := r.Context(), s.st.DB
	action, _ := body["action"].(string)
	content, _ := body["content"].(string)
	id := memoryNumber(body["id"])
	if action != "save" && id == 0 {
		refuse(http.StatusBadRequest, "id required")
		return
	}
	weight := int(memoryNumber(body["weight"]))
	result := map[string]any{"ok": true, "id": id}
	switch action {
	case "save":
		source := "manual"
		var wgt *int
		if body["weight"] != nil {
			wgt = &weight
		}
		var saved memory.Saved
		saved, err = memory.Save(ctx, d, content, wgt, &source)
		result = map[string]any{"ok": true, "memory": saved}
	case "edit":
		result["content"], err = memory.Edit(ctx, d, id, content)
	case "reweight":
		err = memory.Reweight(ctx, d, id, weight)
		result["weight"] = weight
	case "archive":
		err = memory.Archive(ctx, d, id)
		result["archived"] = true
	default:
		refuse(http.StatusBadRequest, "unknown action")
		return
	}
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, result)
	case memory.ErrUnknown, memory.ErrContent, memory.ErrWeight:
		refuse(http.StatusBadRequest, err.Error())
	default:
		s.fail500(w, err)
	}
}
