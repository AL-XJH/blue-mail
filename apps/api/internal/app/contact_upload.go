package app

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

type contactUpload struct {
	Format  string `json:"format"`
	Data    string `json:"data"`
	GroupID string `json:"groupId"`
}

func contactFileFormat(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "vcf" {
		return "vcard"
	}
	return value
}

func readContactUpload(w http.ResponseWriter, r *http.Request) (contactUpload, error) {
	var upload contactUpload
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["groupId"]) > 1 || len(q["format"]) > 1 {
		return upload, errors.New("invalid contact import parameters")
	}
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil && r.Header.Get("Content-Type") != "" {
		return upload, errors.New("invalid content type")
	}
	switch typ {
	case "application/json":
		// Each source byte may use a six-byte JSON escape. Leave room for
		// the envelope, then apply the same decoded file limit as other inputs.
		if err := decodeJSONWithLimit(r, &upload, 6*maxContactImportBytes+(64<<10)); err != nil {
			return upload, err
		}
	case "multipart/form-data":
		r.Body = http.MaxBytesReader(w, r.Body, maxContactImportBytes+(64<<10))
		if err := r.ParseMultipartForm(maxContactImportBytes + (64 << 10)); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return upload, errContactImportLimit
			}
			return upload, errors.New("invalid multipart contact upload")
		}
		defer r.MultipartForm.RemoveAll()
		form := r.MultipartForm
		if len(form.File) != 1 || len(form.File["file"]) != 1 || len(form.Value["groupId"]) > 1 || len(form.Value["format"]) > 1 {
			return upload, errors.New("expected one contact file")
		}
		upload.Format = r.PostForm.Get("format")
		upload.GroupID = r.PostForm.Get("groupId")
		file, err := form.File["file"][0].Open()
		if err != nil {
			return upload, errors.New("cannot open contact file")
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil {
			return upload, errors.New("cannot read contact file")
		}
		upload.Data = string(data)
	case "text/vcard", "text/x-vcard", "text/csv", "text/plain", "application/octet-stream", "":
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxContactImportBytes))
		if err != nil {
			return upload, err
		}
		upload.Data = string(data)
		if typ == "text/csv" {
			upload.Format = "csv"
		} else if typ == "text/vcard" || typ == "text/x-vcard" {
			upload.Format = "vcard"
		}
	default:
		return upload, errors.New("unsupported contact file type")
	}
	if len(upload.Data) > maxContactImportBytes {
		return upload, errContactImportLimit
	}
	if !utf8.ValidString(upload.Data) {
		return upload, errors.New("contact file must be UTF-8")
	}
	upload.Data = strings.TrimPrefix(upload.Data, "\ufeff")
	upload.Format = contactFileFormat(upload.Format)
	if q.Has("format") {
		format := contactFileFormat(q.Get("format"))
		if upload.Format != "" && upload.Format != format {
			return upload, errors.New("conflicting formats")
		}
		upload.Format = format
	}
	if q.Has("groupId") {
		if upload.GroupID != "" && upload.GroupID != q.Get("groupId") {
			return upload, errors.New("conflicting group ids")
		}
		upload.GroupID = q.Get("groupId")
	}
	if len(upload.GroupID) > 64 || strings.TrimSpace(upload.GroupID) != upload.GroupID {
		return upload, errors.New("invalid group id")
	}
	return upload, nil
}

func (a *App) handleImportContacts(w http.ResponseWriter, r *http.Request) {
	upload, err := readContactUpload(w, r)
	b := contactImportBatch{result: contactUploadResult{Errors: []contactImportError{}}}
	if err == nil {
		if upload.Format == "" {
			first, _, _ := strings.Cut(strings.TrimSpace(upload.Data), "\n")
			if strings.EqualFold(strings.TrimSpace(first), "BEGIN:VCARD") {
				upload.Format = "vcard"
			}
		}
		switch upload.Format {
		case "vcard":
			err = parseContactUploadVCards(upload.Data, &b)
		case "", "csv":
			err = parseContactUploadCSV(upload.Data, &b)
		default:
			err = errors.New("unsupported contact format")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.Is(err, errContactImportLimit) || errors.As(err, &tooLarge) {
			respondError(w, 413, errContactImportLimit.Error())
		} else {
			badRequest(w, errors.New("invalid contact file or import parameters"))
		}
		return
	}
	if b.result.Total == 0 {
		badRequest(w, errors.New("no contacts found"))
		return
	}
	tx, session := a.beginContactWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var groups []contactGroup
	if upload.GroupID != "" || b.memberships > 0 {
		groups, _, err = a.loadContactGroups(r.Context(), tx, currentUser(r).ID, "", nil)
		if err != nil {
			respondError(w, 500, "failed to load contact groups")
			return
		}
		if upload.GroupID != "" && contactGroupIndex(groups, upload.GroupID) < 0 {
			respondError(w, 404, "contact group not found")
			return
		}
	}
	ids, err := a.insertContactBatch(r, tx, &b)
	if err != nil {
		respondError(w, 500, "failed to import contacts")
		return
	}
	if upload.GroupID != "" || b.memberships > 0 {
		groups, err = b.assignGroups(groups, ids, upload.GroupID)
		if err != nil {
			respondError(w, 409, "contact group limit exceeded")
			return
		}
		if b.result.MembershipsAdded > 0 && !a.storeContactGroups(w, r, tx, groups) {
			return
		}
	}
	if a.commitSessionWrite(w, tx, session, "failed to import contacts") {
		respondJSON(w, 200, b.result)
	}
}
