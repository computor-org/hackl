package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// read_file on images and PDFs. An image goes to the model as an image, which
// a multimodal model can look at. A PDF becomes text through poppler's
// pdftotext when it is installed; otherwise the model is pointed at a PDF
// tool from an MCP server.

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
}

const (
	maxImageBytes = 8_000_000
	pdfPages      = 20
	pdfTimeout    = 30 * time.Second
)

// ImageMimeType is the MIME type of an image file, or "".
func ImageMimeType(file string) string { return imageTypes[strings.ToLower(filepath.Ext(file))] }

// ImageDataURL reads an image as a data URL, or "" when it is not an image or
// too large.
func ImageDataURL(file string) (string, error) {
	mime := ImageMimeType(file)
	if mime == "" {
		return "", nil
	}
	st, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if st.Size() > maxImageBytes {
		return "", nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// readMedia returns false when file is not a media file.
func readMedia(ctx context.Context, file, shown string, start, end, maxChars int) (Result, bool) {
	if ImageMimeType(file) != "" {
		url, err := ImageDataURL(file)
		if err != nil {
			return Fail("%s", err), true
		}
		if url == "" {
			return Fail("%s is larger than %d MB.", shown, maxImageBytes/1_000_000), true
		}
		return Result{OK: true, Content: fmt.Sprintf("Image %s is attached to this message.", shown), Images: []string{url}}, true
	}
	if strings.ToLower(filepath.Ext(file)) == ".pdf" {
		return readPDF(ctx, file, shown, start, end, maxChars), true
	}
	return Result{}, false
}

func readPDF(ctx context.Context, file, shown string, start, end, maxChars int) Result {
	first := max(1, start)
	last := end
	if last < first {
		last = first + pdfPages - 1
	}
	ctx, cancel := context.WithTimeout(ctx, pdfTimeout)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, "pdftotext", "-layout", "-f", strconv.Itoa(first), "-l", strconv.Itoa(last), file, "-")
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return Fail("%s is a PDF. Reading it needs poppler's pdftotext, which is not installed. Use a PDF tool from an MCP server if one is listed.", shown)
		}
		return Fail("pdftotext could not read %s: %s", shown, strings.SplitN(strings.TrimSpace(errOut.String()), "\n", 2)[0])
	}
	text := strings.TrimSpace(strings.ReplaceAll(out.String(), "\f", "\n[page break]\n"))
	if len(text) > maxChars {
		text = fmt.Sprintf("%s\n[cut at %d characters; read fewer pages with start_line/end_line as page numbers]", text[:maxChars], maxChars)
	}
	if text == "" {
		text = "[no text layer: a scanned PDF]"
	}
	return Result{OK: true, Content: fmt.Sprintf("PDF %s, text of pages %d to %d at most (start_line/end_line select pages):\n%s", shown, first, last, text)}
}
