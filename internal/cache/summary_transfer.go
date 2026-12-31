package cache

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// SummaryRecord is the portable JSONL representation of one cached summary.
// The field order is part of the export contract: review diffs stay stable
// because records never carry timestamps or other run-specific metadata.
type SummaryRecord struct {
	SymbolID      string          `json:"symbol_id"`
	ContentHash   string          `json:"content_hash"`
	SelfHash      string          `json:"self_hash"`
	DepHash       string          `json:"dep_hash"`
	DepManifest   json.RawMessage `json:"dep_manifest,omitempty"`
	Kind          string          `json:"kind"`
	PromptVersion string          `json:"prompt_version"`
	ModelID       string          `json:"model_id"`
	Summary       json.RawMessage `json:"summary"`
}

// ExportResult reports how many records an export wrote.
type ExportResult struct {
	Records int `json:"records"`
}

// ImportOptions controls summary import behavior.
type ImportOptions struct {
	// All imports records whose hashes do not match the current working tree.
	// Structural validation still applies, but stale summaries can be restored
	// as hard/soft-stale entries instead of being skipped.
	All bool
}

// ImportResult is the per-line outcome of one import record.
type ImportResult struct {
	Line        int    `json:"line"`
	SymbolID    string `json:"symbol_id,omitempty"`
	ContentHash string `json:"content_hash,omitempty"`
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
}

// ImportSummary aggregates per-line import outcomes. Skipped records are safe,
// expected conflicts such as stale hashes or an already-present summary.
// Failed records carry invalid JSON or an invalid summary schema.
type ImportSummary struct {
	Total     int            `json:"total"`
	Inserted  int            `json:"inserted"`
	Unchanged int            `json:"unchanged"`
	Skipped   int            `json:"skipped"`
	Failed    int            `json:"failed"`
	Results   []ImportResult `json:"results"`
}

// ExportSummaries writes one canonical JSON object per line, sorted by symbol
// ID and content hash. Summary rows without a symbol-history entry fall back to
// the first working symbol with the same content hash, then to an empty symbol
// ID (importable with --all).
func (c *Cache) ExportSummaries(ctx context.Context, w io.Writer) (ExportResult, error) {
	query := `
SELECT COALESCE(h.symbol_id,
        (SELECT w.id FROM working_symbols w WHERE w.content_hash = c.content_hash ORDER BY w.id LIMIT 1), '') AS symbol_id,
       c.content_hash, c.self_hash, c.dep_hash, COALESCE(h.last_dep_manifest, ''),
       c.kind, c.prompt_version, c.model_id, c.summary_json
FROM ` + c.summaryTable("summary_cache") + ` c
LEFT JOIN ` + c.summaryTable("symbol_history") + ` h
       ON h.last_content_hash = c.content_hash AND h.prompt_version = c.prompt_version
ORDER BY symbol_id, c.content_hash`
	rows, err := c.queryContext(ctx, query)
	if err != nil {
		return ExportResult{}, err
	}
	defer func() { _ = rows.Close() }()

	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	result := ExportResult{}
	for rows.Next() {
		var record SummaryRecord
		var summary, manifest string
		if err := rows.Scan(&record.SymbolID, &record.ContentHash, &record.SelfHash,
			&record.DepHash, &manifest, &record.Kind, &record.PromptVersion, &record.ModelID, &summary); err != nil {
			return result, err
		}
		if strings.TrimSpace(manifest) != "" {
			record.DepManifest = json.RawMessage(manifest)
		}
		record.Summary = json.RawMessage(summary)
		if err := encoder.Encode(record); err != nil {
			return result, err
		}
		result.Records++
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	return result, nil
}

// ImportSummaries streams a JSONL export and inserts each valid record. Read
// and parse failures are reported per line; the function only returns an error
// when the input cannot be read or the write transaction fails. Records are
// never overwritten: identical rows are left untouched, and conflicting rows
// are skipped.
func (c *Cache) ImportSummaries(ctx context.Context, r io.Reader, opts ImportOptions) (ImportSummary, error) {
	summary := ImportSummary{Results: make([]ImportResult, 0)}
	type candidate struct {
		resultIndex int
		record      SummaryRecord
	}
	candidates := make([]candidate, 0)

	reader := bufio.NewReader(r)
	lineNumber := 0
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 || readErr == nil {
			lineNumber++
			text := strings.TrimSpace(line)
			if text != "" {
				summary.Total++
				result := ImportResult{Line: lineNumber}
				record, failure, err := c.validateImportRecord(ctx, text, opts)
				if err != nil {
					return summary, err
				}
				result.SymbolID = record.SymbolID
				result.ContentHash = record.ContentHash
				if failure != nil {
					result.Status = failure.status
					result.Error = failure.message
					if failure.skipped {
						summary.Skipped++
					} else {
						summary.Failed++
					}
					summary.Results = append(summary.Results, result)
				} else {
					summary.Results = append(summary.Results, result)
					candidates = append(candidates, candidate{
						resultIndex: len(summary.Results) - 1,
						record:      record,
					})
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return summary, fmt.Errorf("read summary import: %w", readErr)
		}
	}
	if len(candidates) == 0 {
		return summary, nil
	}

	insertedContentHashes := make([]string, 0, len(candidates))
	err := c.withSummaryWriteTx(ctx, func(tx summaryTx) error {
		for _, item := range candidates {
			record := item.record
			status, err := c.importCandidate(ctx, tx, record)
			if err != nil {
				return err
			}
			result := &summary.Results[item.resultIndex]
			result.Status = status.status
			result.Error = status.message
			switch status.status {
			case "inserted":
				summary.Inserted++
				insertedContentHashes = append(insertedContentHashes, record.ContentHash)
			case "unchanged":
				summary.Unchanged++
			default:
				summary.Skipped++
			}
		}
		return nil
	})
	if err != nil {
		return summary, err
	}
	c.generation.Add(1)
	for _, contentHash := range insertedContentHashes {
		c.forgetTouch(contentHash)
	}
	c.maybeGC(ctx)
	return summary, nil
}

type importStatus struct {
	status  string
	message string
}

type importFailure struct {
	status  string
	message string
	skipped bool
}

func parseImportRecord(text string) (SummaryRecord, *importFailure) {
	var record SummaryRecord
	if err := json.Unmarshal([]byte(text), &record); err != nil {
		return record, &importFailure{status: "invalid_json", message: "invalid record JSON: " + err.Error()}
	}
	if err := validateImportShape(&record); err != nil {
		return record, &importFailure{status: "validation_error", message: err.Error()}
	}
	return record, nil
}

func (c *Cache) validateImportRecord(ctx context.Context, text string, opts ImportOptions) (SummaryRecord, *importFailure, error) {
	record, failure := parseImportRecord(text)
	if failure != nil {
		return record, failure, nil
	}
	if record.PromptVersion != PromptVersion {
		return record, &importFailure{
			status:  "prompt_version_mismatch",
			message: fmt.Sprintf("record prompt_version %q does not match current %q", record.PromptVersion, PromptVersion),
			skipped: true,
		}, nil
	}
	if record.SymbolID == "" && !opts.All {
		return record, &importFailure{
			status:  "unbound",
			message: "record has no symbol_id; use --all to import an unbound summary",
			skipped: true,
		}, nil
	}
	if failure := validateImportSummary(&record); failure != nil {
		return record, failure, nil
	}
	if !opts.All {
		sym, err := c.workingSymbol(ctx, record.SymbolID)
		if errors.Is(err, sql.ErrNoRows) {
			return record, &importFailure{
				status:  "not_found",
				message: "symbol not found in current working tree; use --all to import anyway",
				skipped: true,
			}, nil
		}
		if err != nil {
			// A database failure is not a malformed record; abort the import
			// instead of reporting it as a per-line skip.
			return record, nil, err
		}
		if !sym.Eligible {
			return record, &importFailure{
				status:  "not_eligible",
				message: "symbol is not eligible for summarization",
				skipped: true,
			}, nil
		}
		if sym.Kind != record.Kind || sym.SelfHash != record.SelfHash ||
			sym.DepHash != record.DepHash || sym.ContentHash != record.ContentHash {
			return record, &importFailure{
				status:  "hash_mismatch",
				message: "record hashes do not match the current working tree; use --all to import stale summaries",
				skipped: true,
			}, nil
		}
	}
	return record, nil, nil
}

func validateImportShape(record *SummaryRecord) error {
	if strings.TrimSpace(record.ContentHash) == "" {
		return errors.New("content_hash is required")
	}
	if strings.TrimSpace(record.DepHash) == "" {
		return errors.New("dep_hash is required")
	}
	if strings.TrimSpace(record.PromptVersion) == "" {
		return errors.New("prompt_version is required")
	}
	switch record.Kind {
	case "func", "method", "type", "file", "package", "module":
	default:
		return fmt.Errorf("kind %q is not a summary kind", record.Kind)
	}
	return nil
}

func validateImportSummary(record *SummaryRecord) *importFailure {
	if len(bytes.TrimSpace(record.DepManifest)) > 0 {
		raw, err := compactJSON(record.DepManifest)
		if err != nil {
			return &importFailure{status: "validation_error", message: "invalid dep_manifest JSON: " + err.Error()}
		}
		var deps []index.SummaryDependency
		if err := json.Unmarshal(raw, &deps); err != nil {
			return &importFailure{status: "validation_error", message: "invalid dep_manifest shape: " + err.Error()}
		}
		record.DepManifest = raw
	} else {
		record.DepManifest = nil
	}
	raw, err := compactJSON(record.Summary)
	if err != nil {
		return &importFailure{status: "validation_error", message: "invalid summary JSON: " + err.Error()}
	}
	record.Summary = raw
	if err := validateSummary(record.Kind, record.Summary); err != nil {
		return &importFailure{status: "validation_error", message: err.Error()}
	}
	return nil
}

// summaryTx is the subset of a SQL connection used by import statements.
type summaryTx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// withSummaryWriteTx runs fn inside a transaction that acquires the write lock
// before its first read. A deferred transaction that reads first would attempt
// a read-to-write upgrade later, which SQLite fails immediately with
// SQLITE_BUSY under concurrent writers instead of honoring busy_timeout.
func (c *Cache) withSummaryWriteTx(ctx context.Context, fn func(summaryTx) error) error {
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// importCandidate resolves one structurally valid record inside the summary
// write transaction. It returns inserted/unchanged/conflict and never
// overwrites an existing row.
func (c *Cache) importCandidate(ctx context.Context, tx summaryTx, record SummaryRecord) (importStatus, error) {
	var selfHash, depHash, kind, modelID, summaryJSON string
	err := tx.QueryRowContext(ctx, `
SELECT self_hash, dep_hash, kind, model_id, summary_json
FROM `+c.summaryTable("summary_cache")+`
WHERE content_hash = ? AND prompt_version = ?`,
		record.ContentHash, record.PromptVersion).Scan(&selfHash, &depHash, &kind, &modelID, &summaryJSON)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		now := nowString()
		if _, err := tx.ExecContext(ctx, `
INSERT INTO `+c.summaryTable("summary_cache")+`
    (content_hash, prompt_version, self_hash, dep_hash, kind, model_id, summary_json, created_at, last_accessed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			record.ContentHash, record.PromptVersion, record.SelfHash, record.DepHash,
			record.Kind, record.ModelID, string(record.Summary), now, now); err != nil {
			return importStatus{}, err
		}
		if err := c.importHistory(ctx, tx, record); err != nil {
			return importStatus{}, err
		}
		return importStatus{status: "inserted"}, nil
	case err != nil:
		return importStatus{}, err
	}
	if selfHash != record.SelfHash || depHash != record.DepHash || kind != record.Kind ||
		summaryJSON != string(record.Summary) {
		return importStatus{
			status:  "conflict",
			message: "a different summary already exists for this content hash; not overwritten",
		}, nil
	}
	// The payload is identical, but this record may contribute an additional
	// symbol-history mapping for a shared content hash.
	if err := c.importHistory(ctx, tx, record); err != nil {
		return importStatus{}, err
	}
	return importStatus{status: "unchanged"}, nil
}

func (c *Cache) importHistory(ctx context.Context, tx summaryTx, record SummaryRecord) error {
	if record.SymbolID == "" {
		return nil
	}
	manifest := strings.TrimSpace(string(record.DepManifest))
	_, err := tx.ExecContext(ctx, `
INSERT INTO `+c.summaryTable("symbol_history")+`
    (symbol_id, prompt_version, last_content_hash, last_self_hash, last_dep_hash, last_dep_manifest, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(symbol_id, prompt_version) DO UPDATE SET
    last_content_hash = excluded.last_content_hash,
    last_self_hash = excluded.last_self_hash,
    last_dep_hash = excluded.last_dep_hash,
    last_dep_manifest = CASE
        WHEN excluded.last_dep_manifest <> '' THEN excluded.last_dep_manifest
        WHEN excluded.last_dep_hash = last_dep_hash THEN last_dep_manifest
        ELSE ''
    END,
    updated_at = excluded.updated_at`,
		record.SymbolID, record.PromptVersion, record.ContentHash,
		record.SelfHash, record.DepHash, manifest, nowString())
	return err
}
