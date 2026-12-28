package app

import (
	"archive/tar"
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Exercise the actual URL used by SenderAvatar. The same URL must revalidate
// when the local pack changes, including a change of image format.
func TestLane9SenderMarkPackRefresh(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	dir := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.SenderLogoDir = dir })
	t.Cleanup(clearSenderLogoCache)
	const path = "/api/mail/sender-avatar?domain=accounts.google.com&name=Google"

	// A non-square fallback with a transparent corner makes a blank image or a
	// lost alpha channel distinguishable from the intended artwork.
	art := image.NewNRGBA(image.Rect(0, 0, 32, 16))
	blue := color.NRGBA{R: 32, G: 93, B: 210, A: 255}
	art.SetNRGBA(16, 8, blue)
	var fallback bytes.Buffer
	if err := png.Encode(&fallback, art); err != nil {
		t.Fatal(err)
	}
	install := func(svg string) {
		t.Helper()
		archive, manifest := writeLogoPack(t, []tar.Header{
			{Name: "logos/google.svg", Typeflag: tar.TypeReg, Mode: 0644},
			{Name: "logos/google.png", Typeflag: tar.TypeReg, Mode: 0644},
		}, map[string]string{"logos/google.svg": svg, "logos/google.png": fallback.String()})
		if _, err := applyLogoPack(dir, archive, manifest); err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(previous string, status int) (http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, client.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		if previous != "" {
			req.Header.Set("If-None-Match", "W/"+previous)
		}
		resp, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("avatar HTTP %d, want %d", resp.StatusCode, status)
		}
		if resp.Header.Get("ETag") == "" || resp.Header.Get("Cache-Control") != "private, no-cache" {
			t.Fatal("sender mark must support private revalidation")
		}
		return resp.Header, data
	}

	var previous string
	for _, tc := range []struct{ fill, background string }{
		{"#111", "light-dark(transparent,#e2e8f0)"},
		{"#fff", "light-dark(#334155,transparent)"},
	} {
		// The browser receives a standalone SVG at both list and detail sizes.
		// Pack artwork without a viewBox must retain its 2:1 coordinate system.
		install(`<svg width="32px" height="16px"><g fill="` + tc.fill + `"><rect x="4" y="2" width="24" height="12"/></g></svg>`)
		header, body := fetch(previous, http.StatusOK)
		if header.Get("Content-Type") != "image/svg+xml" || header.Get("ETag") == previous {
			t.Fatalf("%s: expected a fresh SVG", tc.fill)
		}
		var svg struct {
			XMLName xml.Name `xml:"http://www.w3.org/2000/svg svg"`
			ViewBox string   `xml:"viewBox,attr"`
			Style   string   `xml:"style,attr"`
			Group   struct {
				Fill string `xml:"fill,attr"`
				Rect struct {
					Width  string `xml:"width,attr"`
					Height string `xml:"height,attr"`
				} `xml:"rect"`
			} `xml:"g"`
		}
		if err := xml.Unmarshal(body, &svg); err != nil {
			t.Fatal(err)
		}
		if svg.ViewBox != "0 0 32 16" || svg.Group.Fill != tc.fill || svg.Group.Rect.Width != "24" || svg.Group.Rect.Height != "12" {
			t.Fatalf("%s: lost logo geometry or fill: %+v", tc.fill, svg)
		}
		if !strings.Contains(svg.Style, "color-scheme:light dark") || !strings.Contains(svg.Style, "background-color:"+tc.background) {
			t.Fatalf("%s: unsuitable adaptive background %q", tc.fill, svg.Style)
		}
		previous = header.Get("ETag")
		unchanged, data := fetch(previous, http.StatusNotModified)
		if len(data) != 0 || unchanged.Get("ETag") != previous {
			t.Fatal("unmodified image was not reused")
		}
	}

	// A valid XML document with no artwork should let the PNG take over.
	install(`<svg width="32" height="16"><title>Empty</title></svg>`)
	header, body := fetch(previous, http.StatusOK)
	if header.Get("Content-Type") != "image/png" || header.Get("ETag") == previous {
		t.Fatal("empty SVG did not yield a fresh PNG")
	}
	decoded, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, alpha := decoded.At(0, 0).RGBA()
	if decoded.Bounds() != art.Bounds() || alpha != 0 || color.NRGBAModel.Convert(decoded.At(16, 8)) != blue {
		t.Fatal("fallback lost its aspect ratio, transparency or color")
	}
}
