package storage

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type s3ProgressCheckpointStore struct {
	state  Checkpoint
	saved  []Checkpoint
	cancel context.CancelFunc
}

func (s *s3ProgressCheckpointStore) Load(context.Context, string) (*Checkpoint, error) {
	state := s.state
	state.Parts = slices.Clone(state.Parts)
	return &state, nil
}

func (s *s3ProgressCheckpointStore) Save(_ context.Context, _ string, state Checkpoint) error {
	state.Parts = slices.Clone(state.Parts)
	s.state = state
	s.saved = append(s.saved, state)
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	return nil
}

func TestS3ResumePreservesVerifiedPrefixProgress(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "progress-*.age")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	size := 2*transferPartBytes + 137
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(file, 0, size)); err != nil {
		t.Fatal(err)
	}
	a := &artifact{file: file, size: size, sha256: hex.EncodeToString(hash.Sum(nil))}
	parts := make([]CheckpointPart, 3)
	for i := range parts {
		start := int64(i) * transferPartBytes
		partSize := min(transferPartBytes, size-start)
		hash := md5.New()
		if _, err := io.Copy(hash, io.NewSectionReader(file, start, partSize)); err != nil {
			t.Fatal(err)
		}
		parts[i] = CheckpointPart{Number: int32(i + 1), Bytes: partSize, MD5: base64.StdEncoding.EncodeToString(hash.Sum(nil)), ETag: fmt.Sprintf(`"part-%d"`, i+1)}
	}
	for _, tc := range []struct {
		name          string
		known         int
		offset        int64
		change        string
		failPart      int32
		cancel        bool
		wantProgress  int64
		wantBeforePut int64
		wantPuts      []int32
		wantFailure   bool
	}{
		{name: "reuse prefix then upload tail", known: 2, offset: 2 * transferPartBytes, wantProgress: size, wantBeforePut: 2 * transferPartBytes, wantPuts: []int32{3}},
		{name: "reuse prefix then upload fails", known: 2, offset: 2 * transferPartBytes, failPart: 3, wantProgress: 2 * transferPartBytes, wantBeforePut: 2 * transferPartBytes, wantPuts: []int32{3}, wantFailure: true},
		{name: "cancel while saving reused parts", known: 3, offset: size, cancel: true, wantProgress: size, wantFailure: true},
		{name: "repair an older lowered offset", known: 2, offset: transferPartBytes, failPart: 3, wantProgress: 2 * transferPartBytes, wantBeforePut: 2 * transferPartBytes, wantPuts: []int32{3}, wantFailure: true},
		{name: "all parts already uploaded", known: 3, offset: size, wantProgress: size},
		{name: "unordered saved parts", known: 2, offset: 2 * transferPartBytes, change: "reverse", wantProgress: size, wantBeforePut: 2 * transferPartBytes, wantPuts: []int32{3}},
		{name: "remote middle part missing", known: 3, offset: size, change: "missing remote", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
		{name: "repair remote middle part", known: 3, offset: size, change: "missing remote", wantProgress: size, wantBeforePut: transferPartBytes, wantPuts: []int32{2}},
		{name: "remote prefix missing", known: 3, offset: size, change: "missing first", failPart: 1, wantPuts: []int32{1}, wantFailure: true},
		{name: "first upload fails", failPart: 1, wantPuts: []int32{1}, wantFailure: true},
		{name: "remote middle part changed", known: 3, offset: size, change: "etag", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
		{name: "remote middle part resized", known: 3, offset: size, change: "remote size", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
		{name: "saved middle checksum differs", known: 3, offset: size, change: "checksum", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
		{name: "saved middle size differs", known: 3, offset: size, change: "saved size", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
		{name: "remote part has no saved acknowledgement", known: 3, offset: size, change: "missing saved", failPart: 2, wantProgress: transferPartBytes, wantBeforePut: transferPartBytes, wantPuts: []int32{2}, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			destination := s3Destination("progress")
			store := &s3ProgressCheckpointStore{state: Checkpoint{Version: 1, Type: "s3", Binding: "progress-fixture", SHA256: a.sha256, Bytes: size, Name: "blue-mail-0123456789abcdef0123456789abcdef.age", Phase: "uploading", UploadID: "progress-session", Offset: tc.offset, Parts: slices.Clone(parts[:tc.known])}}
			remote := map[int32]CheckpointPart{}
			for _, part := range store.state.Parts {
				remote[part.Number] = part
			}
			switch tc.change {
			case "reverse":
				slices.Reverse(store.state.Parts)
			case "missing remote":
				delete(remote, 2)
			case "missing first":
				delete(remote, 1)
			case "etag", "remote size":
				part := remote[2]
				if tc.change == "etag" {
					part.ETag = `"changed-part"`
				} else {
					part.Bytes--
				}
				remote[2] = part
			case "checksum":
				store.state.Parts[1].MD5 = "different-checksum"
			case "saved size":
				store.state.Parts[1].Bytes--
			case "missing saved":
				store.state.Parts = slices.Delete(store.state.Parts, 1, 2)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				store.cancel = cancel
			}
			var puts []int32
			completed := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}
				setBody := func(body string) { response.Body = io.NopCloser(strings.NewReader(body)) }
				query := r.URL.Query()
				switch {
				case r.Method == http.MethodGet && query.Get("uploadId") != "":
					var body strings.Builder
					body.WriteString("<ListPartsResult><IsTruncated>false</IsTruncated>")
					for number := int32(1); number <= 3; number++ {
						if part, ok := remote[number]; ok {
							fmt.Fprintf(&body, "<Part><PartNumber>%d</PartNumber><Size>%d</Size><ETag>%s</ETag></Part>", number, part.Bytes, part.ETag)
						}
					}
					body.WriteString("</ListPartsResult>")
					setBody(body.String())
				case r.Method == http.MethodPut:
					number, err := strconv.ParseInt(query.Get("partNumber"), 10, 32)
					if err != nil || number < 1 || number > 3 {
						t.Fatalf("invalid uploaded part number: %q", query.Get("partNumber"))
					}
					puts = append(puts, int32(number))
					if store.state.Offset != tc.wantBeforePut {
						t.Errorf("persisted progress before upload = %d, want %d", store.state.Offset, tc.wantBeforePut)
					}
					part := parts[number-1]
					hash := md5.New()
					n, err := io.Copy(hash, r.Body)
					if err != nil || n != part.Bytes || base64.StdEncoding.EncodeToString(hash.Sum(nil)) != part.MD5 {
						t.Fatal("uploaded part differs from source", n, err)
					}
					if tc.failPart == int32(number) {
						response.StatusCode = http.StatusServiceUnavailable
						setBody("<Error><Code>SlowDown</Code></Error>")
					} else {
						remote[int32(number)] = part
						response.Header.Set("ETag", part.ETag)
					}
				case r.Method == http.MethodPost:
					var request struct {
						Parts []struct {
							Number int32  `xml:"PartNumber"`
							ETag   string `xml:"ETag"`
						} `xml:"Part"`
					}
					if err := xml.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Parts) != len(parts) {
						t.Fatal("invalid completion parts", err)
					}
					for i, part := range request.Parts {
						if part.Number != parts[i].Number || part.ETag != parts[i].ETag || remote[part.Number] != parts[i] {
							t.Errorf("completion part %d does not match uploaded data", i+1)
						}
					}
					completed++
					setBody("<CompleteMultipartUploadResult><ETag>complete</ETag></CompleteMultipartUploadResult>")
				case r.Method == http.MethodGet:
					if completed == 0 {
						response.StatusCode = http.StatusNotFound
						setBody("<Error><Code>NoSuchKey</Code></Error>")
					} else {
						response.Header.Set("X-Amz-Meta-Bluemail-Sha256", a.sha256)
						response.Header.Set("X-Amz-Meta-Bluemail-Destination", destination.ID)
						response.Header.Set("X-Amz-Meta-Bluemail-Transfer", store.state.Name)
						response.Header.Set("Content-Length", strconv.FormatInt(size, 10))
						response.ContentLength = size
						response.Body = io.NopCloser(io.NewSectionReader(file, 0, size))
					}
				default:
					t.Fatal("unexpected request method", r.Method)
				}
				return response, nil
			})}
			uploader := &s3Uploader{api: s3.New(s3.Options{BaseEndpoint: aws.String("https://s3.example.invalid"), Region: "auto", UsePathStyle: true, Credentials: aws.AnonymousCredentials{}, RetryMaxAttempts: 1}), client: client, destination: destination, bucket: destination.S3.Bucket, prefix: destination.S3.Prefix, binding: store.state.Binding}
			_, err := uploader.resume(ctx, a, store)
			if (err != nil) != tc.wantFailure {
				t.Fatalf("resume error = %v, want failure %v", err, tc.wantFailure)
			}
			if !slices.Equal(puts, tc.wantPuts) {
				t.Errorf("uploaded parts = %v, want %v", puts, tc.wantPuts)
			}
			if store.state.Offset != tc.wantProgress {
				t.Errorf("saved progress = %d, want %d", store.state.Offset, tc.wantProgress)
			}
			minimum := tc.wantProgress
			if len(tc.wantPuts) > 0 {
				minimum = tc.wantBeforePut
			}
			for _, checkpoint := range store.saved {
				if checkpoint.Offset < minimum {
					t.Errorf("saved intermediate progress %d below verified prefix %d", checkpoint.Offset, minimum)
				}
			}
			if tc.wantFailure && completed != 0 {
				t.Error("interrupted upload was completed")
			}
			if tc.cancel {
				if _, err := uploader.resume(t.Context(), a, store); err != nil {
					t.Fatal("could not resume after interruption", err)
				}
			}
			if !tc.wantFailure || tc.cancel {
				if store.state.Phase != "completed" || store.state.Offset != size || completed != 1 {
					t.Error("upload did not complete exactly once with full progress")
				}
			}
		})
	}
}
