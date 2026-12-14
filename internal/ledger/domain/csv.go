package domain

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"expense-tracker/pkg/money"
)

// MaxImportRows protects the service from huge uploads.
const MaxImportRows = 10000

// RowError describes why one input row was not imported.
type RowError struct {
	Row     int
	Message string
}

// ImportResult is the outcome of a CSV import or bulk create.
type ImportResult struct {
	Total   int
	Created int
	Failed  int
	Errors  []RowError
}

// ParsedRow is a valid CSV row together with its line number.
type ParsedRow struct {
	Line int
	Tx   NewTransaction
}

var ErrEmptyCSV = errors.New("csv is empty")

// Header aliases: English and Russian names used by typical bank exports.
var headerAliases = map[string]string{
	"date": "date", "дата": "date", "дата операции": "date", "дата платежа": "date",
	"amount": "amount", "sum": "amount", "сумма": "amount", "сумма операции": "amount", "сумма платежа": "amount",
	"category": "category", "категория": "category",
	"description": "description", "описание": "description", "назначение": "description", "комментарий": "description",
}

var dateLayouts = []string{DateLayout, "02.01.2006", "02.01.2006 15:04:05", "02.01.2006 15:04", "2006-01-02 15:04:05", "02/01/2006"}

// ParseTransactionsCSV reads a CSV export (comma or semicolon separated, with a
// header row) and returns valid rows and per-row errors. Negative amounts are
// treated as expenses (bank exports often show spending with a minus sign).
func ParseTransactionsCSV(r io.Reader, userID int64) ([]ParsedRow, []RowError, error) {
	br := bufio.NewReader(r)
	// Strip UTF-8 BOM that Excel adds.
	if b, err := br.Peek(3); err == nil && bytes.Equal(b, []byte{0xEF, 0xBB, 0xBF}) {
		_, _ = br.Discard(3)
	}
	firstLine, err := br.Peek(4096)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(firstLine)) == 0 {
		return nil, nil, ErrEmptyCSV
	}

	cr := csv.NewReader(br)
	cr.Comma = detectDelimiter(firstLine)
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true

	header, err := cr.Read()
	if err != nil {
		return nil, nil, fmt.Errorf("read header: %w", err)
	}
	cols := map[string]int{}
	for i, h := range header {
		if canon, ok := headerAliases[strings.ToLower(strings.TrimSpace(h))]; ok {
			if _, dup := cols[canon]; !dup {
				cols[canon] = i
			}
		}
	}
	var missing []string
	for _, req := range []string{"date", "amount", "category"} {
		if _, ok := cols[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return nil, nil, &ValidationError{Fields: map[string]string{
			"header": "missing required columns: " + strings.Join(missing, ", ") + " (expected date, amount, category[, description])",
		}}
	}

	var rows []ParsedRow
	var rowErrs []RowError
	dataRows := 0
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				rowErrs = append(rowErrs, RowError{Row: pe.Line, Message: "malformed csv: " + pe.Err.Error()})
				continue
			}
			return nil, nil, err
		}
		line, _ := cr.FieldPos(0)
		if isBlank(rec) {
			continue
		}
		dataRows++
		if dataRows > MaxImportRows {
			return nil, nil, &ValidationError{Fields: map[string]string{"file": "too many rows, max " + strconv.Itoa(MaxImportRows)}}
		}
		tx, perr := parseRecord(rec, cols, userID)
		if perr != nil {
			rowErrs = append(rowErrs, RowError{Row: line, Message: perr.Error()})
			continue
		}
		rows = append(rows, ParsedRow{Line: line, Tx: tx})
	}
	return rows, rowErrs, nil
}

func parseRecord(rec []string, cols map[string]int, userID int64) (NewTransaction, error) {
	field := func(name string) string {
		i, ok := cols[name]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}
	date, err := parseFlexibleDate(field("date"))
	if err != nil {
		return NewTransaction{}, fmt.Errorf("date: cannot parse %q", field("date"))
	}
	cents, err := money.Parse(field("amount"))
	if err != nil {
		return NewTransaction{}, fmt.Errorf("amount: cannot parse %q", field("amount"))
	}
	if cents < 0 {
		cents = -cents
	}
	tx := NewTransaction{
		UserID:      userID,
		Amount:      Money(cents),
		Category:    field("category"),
		Description: field("description"),
		Date:        date,
	}.Normalize()
	if err := tx.Validate(); err != nil {
		return NewTransaction{}, err
	}
	return tx, nil
}

func parseFlexibleDate(s string) (time.Time, error) {
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("unknown date format")
}

func detectDelimiter(sample []byte) rune {
	line := sample
	if i := bytes.IndexByte(sample, '\n'); i >= 0 {
		line = sample[:i]
	}
	if bytes.Count(line, []byte(";")) > bytes.Count(line, []byte(",")) {
		return ';'
	}
	if bytes.Count(line, []byte("\t")) > bytes.Count(line, []byte(",")) {
		return '\t'
	}
	return ','
}

func isBlank(rec []string) bool {
	for _, f := range rec {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

// WriteTransactionsCSV exports transactions with a header row.
func WriteTransactionsCSV(w io.Writer, txs []Transaction) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"id", "date", "category", "amount", "description"}); err != nil {
		return err
	}
	for _, t := range txs {
		if err := cw.Write([]string{
			strconv.FormatInt(t.ID, 10),
			t.Date.Format(DateLayout),
			t.Category,
			money.Format(int64(t.Amount)),
			t.Description,
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
