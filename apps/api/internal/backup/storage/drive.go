package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const driveFiles = "https://www.googleapis.com/drive/v3/files"

type driveUploader struct {
	client                               *http.Client
	folder, token, destination, resultID string
	cleanup                              func()
	config                               Destination
	binding                              string
}

func (d *driveUploader) close()                  { d.cleanup() }
func (d *driveUploader) objectKey(string) string { return d.resultID }

func driveJSON(response *http.Response, dst any) error {
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(data) > 64<<10 || json.Unmarshal(data, dst) != nil {
		return &uploadError{code: "invalid_provider_response"}
	}
	return nil
}

func driveRequest(ctx context.Context, client *http.Client, method, endpoint, token string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, &uploadError{code: "invalid_request"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	response, err := client.Do(req)
	if err != nil {
		return nil, classify(err)
	}
	return response, nil
}

// CreateDriveBackupFolder always creates a new app-owned folder. Reauthorization
// cannot silently re-use another Google account's old target. Old files remain.
func CreateDriveBackupFolder(ctx context.Context, client *http.Client, token, name, destination string) (string, error) {
	if client == nil || token == "" || !identifierPattern.MatchString(destination) || len(name) > 128 {
		return "", errors.New("invalid Drive folder request")
	}
	data, _ := json.Marshal(map[string]any{"name": "LapisMail Backups - " + name, "mimeType": "application/vnd.google-apps.folder", "appProperties": map[string]string{"blueMailDestination": destination}})
	r, err := driveRequest(ctx, client, "POST", driveFiles+"?fields=id", token, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
		r.Body.Close()
		return "", statusError(r.StatusCode)
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := driveJSON(r, &result); err != nil || !ValidDriveID(result.ID) {
		return "", errors.New("invalid Drive folder response")
	}
	return result.ID, nil
}

// DeleteDriveBackupFolder removes a folder created for an authorization that
// could not be committed locally. The folder was created by this process and
// has not been exposed as a destination, so deleting it cannot remove user data.
func DeleteDriveBackupFolder(ctx context.Context, client *http.Client, token, folder, destination string) error {
	if client == nil || token == "" || !ValidDriveID(folder) || !identifierPattern.MatchString(destination) {
		return errors.New("invalid Drive folder request")
	}
	r, err := driveRequest(ctx, client, http.MethodDelete, driveFiles+"/"+url.PathEscape(folder), token, nil)
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode != http.StatusNoContent && r.StatusCode != http.StatusOK && r.StatusCode != http.StatusNotFound {
		return statusError(r.StatusCode)
	}
	return nil
}

func (d *driveUploader) put(ctx context.Context, name string, body *io.SectionReader, a *artifact) error {
	metadata, _ := json.Marshal(map[string]any{"name": name, "parents": []string{d.folder}, "appProperties": map[string]string{"blueMailDestination": d.destination, "blueMailSHA256": a.sha256}})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&fields=id,size,md5Checksum,parents,appProperties", bytes.NewReader(metadata))
	if err != nil {
		return &uploadError{code: "invalid_request"}
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", "application/octet-stream")
	req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(a.size, 10))
	r, err := d.client.Do(req)
	if err != nil {
		return classify(err)
	}
	location := r.Header.Get("Location")
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return statusError(r.StatusCode)
	}
	if !validDriveSession(location) {
		return &uploadError{code: "invalid_upload_session"}
	}
	u, err := url.Parse(location)
	if err != nil {
		return &uploadError{code: "invalid_upload_session"}
	}
	// Location contains a sensitive session token. Never return/log it. A failed
	// attempt starts a fresh object/session; no overwrite, no remote delete.
	put, err := http.NewRequestWithContext(ctx, "PUT", u.String(), body)
	if err != nil {
		return &uploadError{code: "invalid_request"}
	}
	put.Header.Set("Authorization", "Bearer "+d.token)
	put.Header.Set("Content-Type", "application/octet-stream")
	put.Header.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", a.size-1, a.size))
	put.ContentLength = a.size
	response, err := d.client.Do(put)
	if err != nil {
		return classify(err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		response.Body.Close()
		return statusError(response.StatusCode)
	}
	var result struct {
		ID            string            `json:"id"`
		Size          string            `json:"size"`
		MD5           string            `json:"md5Checksum"`
		Parents       []string          `json:"parents"`
		AppProperties map[string]string `json:"appProperties"`
	}
	if err := driveJSON(response, &result); err != nil {
		return err
	}
	md5Bytes, err := base64.StdEncoding.DecodeString(a.md5)
	parent := false
	for _, id := range result.Parents {
		parent = parent || id == d.folder
	}
	if err != nil || !strings.EqualFold(result.MD5, hex.EncodeToString(md5Bytes)) || !ValidDriveID(result.ID) || result.Size != strconv.FormatInt(a.size, 10) || !parent || result.AppProperties["blueMailSHA256"] != a.sha256 || result.AppProperties["blueMailDestination"] != d.destination {
		return &uploadError{code: "invalid_provider_response"}
	}
	d.resultID = result.ID
	return nil
}
