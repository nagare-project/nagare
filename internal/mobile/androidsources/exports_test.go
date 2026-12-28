package androidsources

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestSAFExportClaimContentResultAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	payload := []byte("verified-android-export-bytes")
	hexSum := testSHA256(payload)

	staging := filepath.Join(tmp, "staging")
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "Show"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staging, "Show", "ep01.mkv"), payload, 0o600))

	// Fail-closed: empty instance rejects Enqueue and HTTP requests.
	emptySvc := NewSAFExportService("", nil)
	require.Error(t, emptySvc.Enqueue(ExportItem{
		JobID: "job-0", FileIdx: 0, FileName: "ep01.mkv", ByteLength: int64(len(payload)),
		SHA256: hexSum, GrantKey: "g", StagingRoot: staging, RelPath: "Show/ep01.mkv",
	}))
	emptyMux := http.NewServeMux()
	emptySvc.Register(emptyMux)
	rec := httptest.NewRecorder()
	emptyMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)

	var lastReceipt ExportReceipt
	svc := NewSAFExportService("inst-a", func(_ ExportItem, r ExportReceipt) {
		lastReceipt = r
	})
	now := time.Now()
	svc.now = func() time.Time { return now }

	mux := http.NewServeMux()
	svc.Register(mux)

	// Reject traversal path, bad fileName, bad SHA256, and mismatched instance on enqueue.
	require.Error(t, svc.Enqueue(ExportItem{
		JobID: "job-bad", FileIdx: 0, FileName: "x.mkv", ByteLength: 1, SHA256: hexSum,
		GrantKey: "g1", StagingRoot: staging, RelPath: "../secret",
	}))
	require.Error(t, svc.Enqueue(ExportItem{
		JobID: "job-badname", FileIdx: 0, FileName: "../x.mkv", ByteLength: 1, SHA256: hexSum,
		GrantKey: "g1", StagingRoot: staging, RelPath: "Show/ep01.mkv",
	}))
	require.Error(t, svc.Enqueue(ExportItem{
		JobID: "job-badsha", FileIdx: 0, FileName: "x.mkv", ByteLength: 1, SHA256: "abcd",
		GrantKey: "g1", StagingRoot: staging, RelPath: "Show/ep01.mkv",
	}))
	require.Error(t, svc.Enqueue(ExportItem{
		Instance: "inst-b", JobID: "job-inst", FileIdx: 0, FileName: "x.mkv", ByteLength: 1, SHA256: hexSum,
		GrantKey: "g1", StagingRoot: staging, RelPath: "Show/ep01.mkv",
	}))

	// Empty claim returns item: null.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"item":null`)

	// Enqueue valid item & claim ticket.
	require.NoError(t, svc.Enqueue(ExportItem{
		JobID: "job-1", Generation: 2, FileIdx: 0, FileName: "ep01.mkv",
		ByteLength: int64(len(payload)), SHA256: hexSum, GrantKey: "tree-1",
		StagingRoot: staging, RelPath: "Show/ep01.mkv",
	}))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var claimed struct {
		Data struct {
			Item struct {
				Ticket   string `json:"ticket"`
				FileName string `json:"fileName"`
				SHA256   string `json:"sha256"`
			} `json:"item"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimed))
	ticket := claimed.Data.Item.Ticket
	require.Len(t, ticket, 32)
	assert.Equal(t, "ep01.mkv", claimed.Data.Item.FileName)
	assert.NotContains(t, rec.Body.String(), staging)

	// Content streams exact bytes with nosniff + no-store.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mobile/exports/"+ticket+"/content", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, payload, rec.Body.Bytes())
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	// Reject non-content:// URI and unknown errorCode.
	badURI, _ := json.Marshal(ExportReceipt{PublishedURI: "file:///etc/passwd", SHA256: hexSum})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(badURI)))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	badErr, _ := json.Marshal(ExportReceipt{ErrorCode: "ARBITRARY_ERROR"})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(badErr)))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Mismatched SHA-256 receipt -> 409 conflict.
	badBody, _ := json.Marshal(ExportReceipt{PublishedURI: "content://tree/doc1", SHA256: testSHA256([]byte("other"))})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(badBody)))
	assert.Equal(t, http.StatusConflict, rec.Code)

	// Valid receipt -> 200, duplicate identical receipt -> 200 idempotent, content now returns 410 Gone.
	okReceipt := ExportReceipt{TempURI: "content://tree/tmp1", PublishedURI: "content://tree/doc1", SHA256: hexSum}
	okBody, _ := json.Marshal(okReceipt)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(okBody)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, okReceipt, lastReceipt)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mobile/exports/"+ticket+"/content", nil))
	assert.Equal(t, http.StatusGone, rec.Code)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(okBody)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"duplicate":true`)

	// Symlink inside staging must be rejected with 403.
	secretFile := filepath.Join(tmp, "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte("topsecret"), 0o600))
	require.NoError(t, os.Symlink(secretFile, filepath.Join(staging, "evil.mkv")))
	require.NoError(t, svc.Enqueue(ExportItem{
		JobID: "job-sym", FileIdx: 0, FileName: "evil.mkv", ByteLength: 9, SHA256: testSHA256([]byte("topsecret")),
		GrantKey: "tree-1", StagingRoot: staging, RelPath: "evil.mkv",
	}))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimed))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mobile/exports/"+claimed.Data.Item.Ticket+"/content", nil))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestSAFExportAuthRevokedPreservesSourceAndIsIdempotent(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "staging")
	require.NoError(t, os.MkdirAll(staging, 0o700))
	hexSum := testSHA256([]byte("0123456789"))
	svc := NewSAFExportService("inst-a", nil)
	require.NoError(t, svc.Enqueue(ExportItem{
		JobID: "job-auth", FileIdx: 0, FileName: "ep.mkv", ByteLength: 10, SHA256: hexSum,
		GrantKey: "tree-1", StagingRoot: staging, RelPath: "ep.mkv",
	}))
	mux := http.NewServeMux()
	svc.Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	var claimed struct {
		Data struct {
			Item struct {
				Ticket string `json:"ticket"`
			} `json:"item"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimed))
	ticket := claimed.Data.Item.Ticket

	body, _ := json.Marshal(ExportReceipt{ErrorCode: errExportAuthRevoked})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"sourcePreserved":true`)
	assert.Contains(t, rec.Body.String(), `"retryAfterMs"`)

	// Duplicate AUTH_REVOKED report returns 200 idempotent.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/"+ticket+"/result", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"duplicate":true`)

	// Item is re-queued for retry after re-authorization.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/exports/claim", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), `"item":null`)
}
