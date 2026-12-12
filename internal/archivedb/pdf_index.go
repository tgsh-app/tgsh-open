package archivedb

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	pdfHeader       = "%PDF-"
	pdfHeaderWindow = 1024
	maxPDFBytes     = 64 << 20
	maxPDFTextBytes = 8 << 20
	pdfTextTimeout  = 30 * time.Second
)

const (
	pdfIndexed = "indexed"
	pdfNoText  = "no_text"
	pdfInvalid = "invalid_pdf"
)

const pdfCacheSchema = `
CREATE TABLE IF NOT EXISTS pdf_text_cache (
	sha256 TEXT PRIMARY KEY NOT NULL REFERENCES blobs(sha256),
	status TEXT NOT NULL CHECK (status IN ('indexed', 'no_text', 'invalid_pdf')),
	text TEXT NOT NULL,
	CHECK ((status = 'indexed') = (text <> ''))
) STRICT;`

var (
	errPDFOutputLimit = errors.New("PDF text exceeds output limit")
	errPDFTimeout     = errors.New("PDF text extraction timed out")
	errPDFInvalid     = errors.New("Poppler could not open the PDF")
	errPDFRestricted  = errors.New("PDF permissions restrict text extraction")
	errPDFExtraction  = errors.New("Poppler text extraction failed")
)

type PDFIndexResult struct {
	Files []PDFIndexFile `json:"files"`
}

type PDFIndexFile struct {
	SHA256 string `json:"sha256"`
	Status string `json:"status"`
}

// IndexPDFs caches text from stored PDF documents using local Poppler.
func IndexPDFs(ctx context.Context, dbPath string) (PDFIndexResult, error) {
	return indexPDFs(ctx, dbPath, popplerText)
}

func indexPDFs(ctx context.Context, dbPath string, extract func(context.Context, []byte) (string, error)) (PDFIndexResult, error) {
	if strings.TrimSpace(dbPath) == "" {
		return PDFIndexResult{}, errors.New("archive index-pdf requires --db FILE")
	}
	// Use a direct connection so indexing does not migrate an older archive.
	db, err := openDB(dbPath, "rw", false)
	if err != nil {
		return PDFIndexResult{}, err
	}
	defer db.Close()
	if _, err := readSchemaVersion(ctx, db); err != nil {
		return PDFIndexResult{}, err
	}
	if _, err := db.ExecContext(ctx, pdfCacheSchema); err != nil {
		return PDFIndexResult{}, err
	}
	hashes, err := pdfCandidates(ctx, db)
	if err != nil {
		return PDFIndexResult{}, err
	}
	result := PDFIndexResult{Files: make([]PDFIndexFile, 0, len(hashes))}
	for _, hash := range hashes {
		status, err := indexPDF(ctx, db, hash, extract)
		if err != nil {
			return PDFIndexResult{}, fmt.Errorf("index PDF %q: %w", hash, err)
		}
		result.Files = append(result.Files, PDFIndexFile{SHA256: hash, Status: status})
	}
	return result, nil
}

func pdfCandidates(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT o.sha256
		FROM message_observations o LEFT JOIN blobs b ON b.sha256 = o.sha256
		WHERE o.media = 'document' AND o.file_status = 'stored'
		  AND (lower(trim(o.mime_type)) = 'application/pdf'
		       OR lower(substr(o.original_name, -4)) = '.pdf'
		       OR lower(substr(o.file_path, -4)) = '.pdf'
		       OR CASE WHEN length(b.data) <= ?
		               THEN instr(substr(b.data, 1, ?), CAST(? AS BLOB)) > 0 END)
		ORDER BY o.sha256`, maxPDFBytes, pdfHeaderWindow, pdfHeader)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		hashes = append(hashes, hash)
	}
	return hashes, rows.Err()
}

func indexPDF(ctx context.Context, db *sql.DB, hash string, extract func(context.Context, []byte) (string, error)) (string, error) {
	var data []byte
	var tooLarge bool
	var cached string
	err := db.QueryRowContext(ctx, `
		SELECT length(b.data) > ?, CASE WHEN length(b.data) <= ? THEN b.data END,
		       coalesce(c.status, '')
		FROM blobs b LEFT JOIN pdf_text_cache c ON c.sha256 = b.sha256
		WHERE b.sha256 = ?`, maxPDFBytes, maxPDFBytes, hash).Scan(&tooLarge, &data, &cached)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "missing_blob", nil
	case err != nil:
		return "", err
	case tooLarge:
		return "input_limit", nil
	case digest(data) != hash:
		return "hash_mismatch", nil
	case cached != "":
		return cached, nil
	}

	status := pdfInvalid
	var content string
	if bytes.Contains(data[:min(len(data), pdfHeaderWindow)], []byte(pdfHeader)) {
		text, err := extract(ctx, data)
		switch {
		case errors.Is(err, errPDFTimeout):
			return "timeout", nil
		case errors.Is(err, errPDFOutputLimit):
			return "output_limit", nil
		case errors.Is(err, errPDFRestricted):
			return "restricted_pdf", nil
		case errors.Is(err, errPDFExtraction):
			return "extraction_failed", nil
		case errors.Is(err, errPDFInvalid):
			// Keep the invalid status set above.
		case err != nil:
			return "", err
		default:
			content = pdfNormalizeSpace(text)
			status = pdfIndexed
			if content == "" {
				status = pdfNoText
			}
		}
	}

	// Each file is committed independently and extraction holds no write lock.
	// If another indexer won the insert, return the persisted status.
	err = db.QueryRowContext(ctx, `
		INSERT INTO pdf_text_cache (sha256, status, text) VALUES (?, ?, ?)
		ON CONFLICT (sha256) DO NOTHING RETURNING status`, hash, status, content).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		err = db.QueryRowContext(ctx, "SELECT status FROM pdf_text_cache WHERE sha256 = ?", hash).Scan(&status)
	}
	return status, err
}

func pdfNormalizeSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func popplerText(ctx context.Context, data []byte) (string, error) {
	processCtx, cancel := context.WithTimeout(ctx, pdfTextTimeout)
	defer cancel()
	cmd := exec.CommandContext(processCtx, "pdftotext", "-enc", "UTF-8", "-", "-")
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(data)
	out := pdfTextOutput{cancel: cancel}
	cmd.Stdout = &out
	err := cmd.Run()
	var exited *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case out.exceeded:
		return "", errPDFOutputLimit
	case errors.Is(processCtx.Err(), context.DeadlineExceeded):
		return "", errPDFTimeout
	case errors.Is(err, exec.ErrNotFound):
		return "", errors.New("archive index-pdf requires Poppler pdftotext on PATH")
	case errors.As(err, &exited):
		switch exited.ExitCode() {
		case 1:
			return "", errPDFInvalid
		case 3:
			return "", errPDFRestricted
		default:
			return "", errPDFExtraction
		}
	case err != nil:
		return "", fmt.Errorf("run Poppler pdftotext: %w", err)
	}
	return out.buf.String(), nil
}

type pdfTextOutput struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	exceeded bool
}

func (w *pdfTextOutput) Write(p []byte) (int, error) {
	if len(p) > maxPDFTextBytes-w.buf.Len() {
		w.exceeded = true
		w.cancel()
		return 0, errPDFOutputLimit
	}
	return w.buf.Write(p)
}
