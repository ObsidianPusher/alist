package s3server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/cmd/flags"
	"github.com/aws/aws-sdk-go/aws/credentials"
	awsv4 "github.com/aws/aws-sdk-go/aws/signer/v4"
	"github.com/stretchr/testify/require"
)

func TestVerifyRequestSignatureRejectsTamperedPayload(t *testing.T) {
	cfg := &Config{AccessKeyID: "audit-access", SecretAccessKey: "audit-secret", Region: "us-east-1"}
	original := []byte("original payload")
	req := httptest.NewRequest(http.MethodPut, "http://example.com/bucket/test.txt", bytes.NewReader(original))
	sum := sha256.Sum256(original)
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
	signer := awsv4.NewSigner(credentials.NewStaticCredentials(cfg.AccessKeyID, cfg.SecretAccessKey, ""))
	signer.DisableURIPathEscaping = true
	_, err := signer.Sign(req, bytes.NewReader(original), "s3", cfg.Region, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, verifyRequestSignature(req, bytes.NewReader(original), cfg))
	require.Error(t, verifyRequestSignature(req, bytes.NewReader([]byte("tampered payload")), cfg), "signed body was changed but authentication still accepted it")
}

func TestCompleteMultipartUploadRejectsTargetChange(t *testing.T) {
	previous := flags.DataDir
	flags.DataDir = t.TempDir()
	t.Cleanup(func() { flags.DataDir = previous })
	root := t.TempDir()
	cfg := &Config{Buckets: map[string]bucketMappingTarget{"bucket": {localRootPath: root}}}
	upload, err := createMultipartUpload("bucket", "original.txt", root, filepath.Join(root, "original.txt"), "text/plain")
	require.NoError(t, err)
	t.Cleanup(func() { removeMultipartUpload(upload.UploadID) })
	part, err := upload.storePart(strings.NewReader("test part"), 1)
	require.NoError(t, err)
	for _, target := range []struct{ bucket, key string }{{"other", "original.txt"}, {"bucket", "other.txt"}, {"bucket", "original.txt"}} {
		body := strings.NewReader(fmt.Sprintf("<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>", part.ETag))
		req := httptest.NewRequest(http.MethodPost, "http://example.com/?uploadId="+upload.UploadID, nil)
		rec := httptest.NewRecorder()
		(&handler{}).serveCompleteMultipartUpload(rec, req, cfg, target.bucket, target.key, body)
		if target.bucket == "bucket" && target.key == "original.txt" {
			require.Equal(t, 200, rec.Code, rec.Body.String())
			content, err := os.ReadFile(filepath.Join(root, "original.txt"))
			require.NoError(t, err)
			require.Equal(t, "test part", string(content))
		} else {
			require.Equal(t, 404, rec.Code)
			require.Contains(t, rec.Body.String(), "NoSuchUpload")
			_, exists := getMultipartUpload(upload.UploadID)
			require.True(t, exists)
			require.NoFileExists(t, filepath.Join(root, "other.txt"))
			require.NoFileExists(t, filepath.Join(root, "original.txt"))
		}
	}
}

func TestUploadPartRejectsTargetChange(t *testing.T) {
	upload, err := createMultipartUpload("bucket", "original.txt", t.TempDir(), "unused", "text/plain")
	require.NoError(t, err)
	defer removeMultipartUpload(upload.UploadID)
	for _, target := range []struct{ bucket, key string }{{"other", "original.txt"}, {"bucket", "other.txt"}, {"bucket", "original.txt"}} {
		req := httptest.NewRequest(http.MethodPut, "http://example.com/?uploadId="+upload.UploadID+"&partNumber=1", nil)
		rec := httptest.NewRecorder()
		(&handler{}).serveUploadPart(rec, req, nil, target.bucket, target.key, strings.NewReader("test part"))
		if target.bucket == "bucket" && target.key == "original.txt" {
			require.Equal(t, 200, rec.Code)
		} else {
			require.Equal(t, 404, rec.Code)
			require.Contains(t, rec.Body.String(), "NoSuchUpload")
			parts, err := upload.completedParts(nil)
			require.NoError(t, err)
			require.Empty(t, parts)
		}
	}
}

func TestPayloadHashDeclaration(t *testing.T) {
	sum := sha256.Sum256([]byte("original"))
	digest := hex.EncodeToString(sum[:])
	for _, source := range []string{"header", "query"} {
		for _, tc := range []struct {
			name, declared, body string
			valid                bool
		}{
			{"valid", digest, "original", true},
			{"tampered", digest, "changed", false},
			{"unsigned", "UNSIGNED-PAYLOAD", "anything", true},
			{"empty", emptyStringSHA256(), "", true},
			{"invalid", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "anything", false},
		} {
			t.Run(source+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPut, "http://example.com/bucket/key", nil)
				if source == "header" {
					req.Header.Set("X-Amz-Content-Sha256", tc.declared)
				} else {
					q := req.URL.Query()
					q.Set("X-Amz-Content-Sha256", tc.declared)
					req.URL.RawQuery = q.Encode()
				}
				body := strings.NewReader(tc.body)
				_, err := payloadHashCandidates(req, body, s3AuthInfo{})
				if tc.valid {
					require.NoError(t, err)
					require.Equal(t, len(tc.body), body.Len())
				} else {
					require.Error(t, err)
				}
			})
		}
	}
}
