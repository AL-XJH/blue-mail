package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/logging"
)

var ErrRemoteObjectMissing = errors.New("receipted remote object is unavailable")

const (
	retentionReadbackFloor          = 5 * time.Minute
	retentionReadbackBytesPerSecond = 4 << 20
)

// Give readback a fixed protocol allowance plus size-based transfer time, so a
// valid large artifact is not guaranteed to fail on a slower remote link.
func retentionReadbackTimeout(size int64) time.Duration {
	transfer := time.Duration((size+retentionReadbackBytesPerSecond-1)/retentionReadbackBytesPerSecond) * time.Second
	return retentionReadbackFloor + transfer
}

func retentionReadbackContext(ctx context.Context, size int64) (context.Context, context.CancelFunc) {
	timeout := retentionReadbackTimeout(size)
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > timeout {
			timeout = remaining
		}
	}
	return context.WithTimeout(ctx, timeout)
}

func retentionReadbackFailure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("retention readback failed")
}

// VerifyRemote reads back the complete ciphertext against a separately trusted
// receipt. This is transport verification, not an age decryption exercise.
func VerifyRemote(ctx context.Context, d Destination, object, expected string, size int64, c Credentials) error {
	return retainRemote(ctx, d, object, expected, size, c, false, nil)
}

// DeleteVerifiedGuarded also rechecks the caller's live authorization after the
// potentially long readback, immediately before constructing the DELETE request.
func DeleteVerifiedGuarded(ctx context.Context, d Destination, object, expected string, size int64, c Credentials, beforeDelete func(context.Context) error) error {
	if beforeDelete == nil {
		return errors.New("retention authorization guard required")
	}
	return retainRemote(ctx, d, object, expected, size, c, true, nil, beforeDelete)
}

func retainRemote(ctx context.Context, d Destination, object, expected string, size int64, c Credentials, remove bool, client *http.Client, guards ...func(context.Context) error) error {
	if err := (Config{Version: 1, Destinations: []Destination{d}}).Validate(); err != nil || !validDownloadObject(d, object) || !validDownloadCredentials(d, c) || size < 1 || size > MaxUploadBytes {
		return errors.New("invalid retention object or credentials")
	}
	want, err := hex.DecodeString(expected)
	if err != nil || len(want) != sha256.Size {
		return errors.New("invalid retention receipt")
	}
	ctx, cancel := retentionReadbackContext(ctx, size)
	defer cancel()
	cleanup := func() {}
	if client == nil {
		client, cleanup = downloadClient(d)
		if remove {
			client.Transport.(*restrictedTransport).methods[http.MethodDelete] = true
		}
	}
	defer cleanup()
	checkDelete := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, guard := range guards {
			if err := guard(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	// A previous attempt may have deleted only the ciphertext. Keep the
	// receipt retryable until the paired discovery index is gone too.
	missing := func() error {
		if remove {
			if err := deleteRecoveryIndexSidecar(ctx, d, object, c, client, checkDelete); err != nil {
				return err
			}
		}
		return ErrRemoteObjectMissing
	}
	body, err := openDownload(ctx, d, object, strings.ToLower(expected), c, client)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var remote *uploadError
		if errors.As(err, &remote) && remote.code == "object_missing" {
			return missing()
		}
		return err
	}
	defer body.Close()
	hash := sha256.New()
	const ageHeader = "age-encryption.org/v1\n"
	header := make([]byte, len(ageHeader))
	if _, err := io.ReadFull(body, header); err != nil || string(header) != ageHeader {
		return retentionReadbackFailure(ctx)
	}
	hash.Write(header)
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, body}, size+1))
	if err != nil || ctx.Err() != nil || n+int64(len(header)) != size || hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(expected) {
		return retentionReadbackFailure(ctx)
	}
	if !remove {
		return nil
	}
	tag := body.(*remoteDownload).etag
	if d.Type != "drive" {
		// RFC 9110 strong entity-tag; reject weak, missing, malformed or injected tags.
		// Drive has no conditional delete, so it is exempt (see the DELETE below).
		if len(tag) < 3 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
			return errors.New("retention requires a strong entity tag")
		}
		for _, b := range []byte(tag[1 : len(tag)-1]) {
			if b < 0x21 || b == '"' || b == 0x7f {
				return errors.New("retention requires a strong entity tag")
			}
		}
	}
	if err := checkDelete(); err != nil {
		return err
	}
	if d.Type == "s3" {
		api := s3.New(s3.Options{BaseEndpoint: aws.String(d.S3.Endpoint), Region: d.S3.Region, UsePathStyle: d.S3.PathStyle,
			HTTPClient: retentionS3Client{client}, RetryMaxAttempts: 1, Logger: logging.Nop{},
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Source: "BlueMailBackupRetention"}, nil
			})})
		_, err := api.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(d.S3.Bucket), Key: aws.String(object), IfMatch: aws.String(tag)})
		// #55：删除已成功就是成功，ctx 恰好到期不应改判失败。
		if err == nil {
			if sidecarErr := deleteRecoveryIndexSidecar(ctx, d, object, c, client, checkDelete); sidecarErr != nil {
				return sidecarErr
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = classifyRetentionDelete(err); errors.Is(err, ErrRemoteObjectMissing) {
			return missing()
		}
		return err
	}
	endpoint := driveFiles + "/" + url.PathEscape(object)
	if d.Type == "webdav" {
		u, _ := endpointURLWithPolicy(d.WebDAV.URL, d.NetworkPolicy)
		u.Path = strings.TrimSuffix(u.Path, "/") + "/" + object
		endpoint = u.String()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return errors.New("invalid retention request")
	}
	// Google Drive files.delete takes no If-Match and its identity was already
	// proven by the readback plus the parents/appProperties metadata check.
	if d.Type != "drive" {
		req.Header.Set("If-Match", tag)
	}
	if d.Type == "webdav" {
		req.SetBasicAuth(c.Username, c.Password)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.DriveAccessToken)
	}
	r, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return classify(err)
	}
	if !confirmedDeleteResponse(r) {
		if r.StatusCode == http.StatusNotFound {
			return missing()
		}
		return classifyRetentionDelete(statusError(r.StatusCode))
	}
	return deleteRecoveryIndexSidecar(ctx, d, object, c, client, checkDelete)
}

// Drive and WebDAV can confirm a delete with 204 or an empty 200. A
// provider error page or a truncated response must leave the receipt retryable.
func confirmedDeleteResponse(r *http.Response) bool {
	defer r.Body.Close()
	switch r.StatusCode {
	case http.StatusNoContent:
		return true
	case http.StatusOK:
		var first [1]byte
		_, err := io.ReadFull(r.Body, first[:])
		return err == io.EOF
	default:
		return false
	}
}

// classifyRetentionDelete keeps the public missing-object sentinel for a
// concurrent deletion between readback and the conditional DELETE.
func classifyRetentionDelete(err error) error {
	err = classify(err)
	var remote *uploadError
	if errors.As(err, &remote) && remote.code == "object_missing" {
		return ErrRemoteObjectMissing
	}
	return err
}

type retentionS3Client struct{ client *http.Client }

func (c retentionS3Client) Do(req *http.Request) (*http.Response, error) {
	r, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if r.StatusCode >= 200 && r.StatusCode < 300 && r.StatusCode != http.StatusNoContent {
		r.Body.Close()
		return nil, errors.New("retention deletion not confirmed")
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(r.Body, 64<<10), r.Body}
	return r, nil
}
