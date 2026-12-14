package domain

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestParseTransactionsCSV(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantRows   int
		wantErrors []int // line numbers with errors
		wantFatal  bool
	}{
		{
			name:     "english comma",
			input:    "date,amount,category,description\n2026-03-01,1500.50,Food,lunch\n2026-03-02,200,taxi,\n",
			wantRows: 2,
		},
		{
			name:     "russian bank export with semicolons, BOM and negative amounts",
			input:    "\ufeffДата операции;Сумма операции;Категория;Описание\n01.03.2026;-1 500,50;Супермаркеты;Пятёрочка\n02.03.2026 14:05:00;-320,00;Транспорт;Метро\n",
			wantRows: 2,
		},
		{
			name:       "row errors are reported with line numbers",
			input:      "date,amount,category\n2026-03-01,100,food\nnot-a-date,100,food\n2026-03-03,abc,food\n2026-03-04,100,\n2026-03-05,0,food\n",
			wantRows:   1,
			wantErrors: []int{3, 4, 5, 6},
		},
		{
			name:     "blank lines are skipped",
			input:    "date,amount,category\n\n2026-03-01,100,food\n,,\n",
			wantRows: 1,
		},
		{
			name:      "missing required column",
			input:     "date,amount\n2026-03-01,100\n",
			wantFatal: true,
		},
		{
			name:      "empty file",
			input:     "",
			wantFatal: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, rowErrs, err := ParseTransactionsCSV(strings.NewReader(tt.input), 7)
			if tt.wantFatal {
				if err == nil {
					t.Fatal("expected fatal error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(rows) != tt.wantRows {
				t.Fatalf("rows = %d, want %d (errors: %+v)", len(rows), tt.wantRows, rowErrs)
			}
			if len(rowErrs) != len(tt.wantErrors) {
				t.Fatalf("row errors = %+v, want lines %v", rowErrs, tt.wantErrors)
			}
			for i, line := range tt.wantErrors {
				if rowErrs[i].Row != line {
					t.Fatalf("error %d at line %d, want %d", i, rowErrs[i].Row, line)
				}
			}
			for _, r := range rows {
				if r.Tx.UserID != 7 || r.Tx.Amount <= 0 {
					t.Fatalf("bad row %+v", r)
				}
			}
		})
	}
}

func TestParseRussianExportValues(t *testing.T) {
	in := "Дата;Сумма;Категория;Описание\n01.03.2026;-1 500,50;  Супермаркеты ;Пятёрочка\n"
	rows, _, err := ParseTransactionsCSV(strings.NewReader(in), 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	tx := rows[0].Tx
	if tx.Amount != 150050 || tx.Category != "супермаркеты" || tx.Date.Format(DateLayout) != "2026-03-01" {
		t.Fatalf("parsed %+v", tx)
	}
}

func TestEmptyCSVError(t *testing.T) {
	_, _, err := ParseTransactionsCSV(strings.NewReader("  \n"), 1)
	if !errors.Is(err, ErrEmptyCSV) {
		t.Fatalf("err = %v", err)
	}
}

func TestWriteTransactionsCSVRoundTrip(t *testing.T) {
	txs := []Transaction{
		{ID: 1, Amount: 150050, Category: "food", Description: `lunch, "big"`, Date: d("2026-03-01")},
		{ID: 2, Amount: 99, Category: "taxi", Date: d("2026-03-02")},
	}
	var buf bytes.Buffer
	if err := WriteTransactionsCSV(&buf, txs); err != nil {
		t.Fatal(err)
	}
	want := "id,date,category,amount,description\n1,2026-03-01,food,1500.50,\"lunch, \"\"big\"\"\"\n2,2026-03-02,taxi,0.99,\n"
	if buf.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
	// The export can be imported back.
	rows, rowErrs, err := ParseTransactionsCSV(&buf, 1)
	if err != nil || len(rowErrs) != 0 || len(rows) != 2 || rows[0].Tx.Amount != 150050 {
		t.Fatalf("round trip failed: rows=%+v errs=%+v err=%v", rows, rowErrs, err)
	}
}
