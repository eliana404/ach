// Licensed to The Moov Authors under one or more contributor
// license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright
// ownership. The Moov Authors licenses this file to you under
// the Apache License, Version 2.0 (the "License"); you may
// not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/moov-io/ach"
	"github.com/moov-io/base/log"

	kitlog "github.com/go-kit/log"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"
)

const (
	// latin1Name has É followed by a nonbreaking space. Their ISO-8859-1 bytes (C9 A0) are
	// also one valid UTF-8 character, so charset detection can pick the wrong encoding.
	latin1Name  = "REN\u00c9\u00a0EXAMPLE"
	latin1Trace = "091400600000001"

	latin1ContentType = "text/plain; charset=ISO-8859-1"
)

// mockReturnFile returns a file with one returned PPD debit for individualName.
func mockReturnFile(t *testing.T, individualName string) *ach.File {
	t.Helper()

	bh := ach.NewBatchHeader()
	bh.ServiceClassCode = ach.DebitsOnly
	bh.StandardEntryClassCode = ach.PPD
	bh.CompanyName = "Example Co"
	bh.CompanyIdentification = "123456789"
	bh.CompanyEntryDescription = "TESTPAY"
	bh.EffectiveEntryDate = "300102"
	bh.ODFIIdentification = "09140060"

	entry := ach.NewEntryDetail()
	entry.TransactionCode = ach.CheckingReturnNOCDebit
	entry.SetRDFI("231380104")
	entry.DFIAccountNumber = "000111222"
	entry.Amount = 12345
	entry.IndividualName = individualName
	entry.TraceNumber = latin1Trace
	entry.AddendaRecordIndicator = 1
	entry.Category = ach.CategoryReturn

	addenda99 := ach.NewAddenda99()
	addenda99.ReturnCode = "R01"
	addenda99.OriginalTrace = "231380100000001"
	addenda99.OriginalDFI = "23138010"
	addenda99.TraceNumber = latin1Trace
	entry.Addenda99 = addenda99

	batch, err := ach.NewBatch(bh)
	require.NoError(t, err)
	batch.AddEntry(entry)
	require.NoError(t, batch.Create())

	file := ach.NewFile()
	file.ID = "return"
	file.SetHeader(*mockFileHeader())
	file.AddBatch(batch)
	require.NoError(t, file.Create())
	require.NoError(t, file.Validate())
	return file
}

// getReturnContents stores a return for individualName and gets its raw contents over HTTP.
func getReturnContents(t *testing.T, individualName string) (http.Handler, []byte) {
	t.Helper()

	repo := NewRepositoryInMemory(testTTLDuration, log.NewNopLogger())
	require.NoError(t, repo.StoreFile(mockReturnFile(t, individualName)))
	handler := MakeHTTPHandler(NewService(repo), repo, kitlog.NewNopLogger())

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/files/return/contents", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, latin1ContentType, w.Header().Get("Content-Type"))

	contents := w.Body.Bytes()
	for _, record := range bytes.Split(bytes.TrimSuffix(contents, []byte("\n")), []byte("\n")) {
		require.Len(t, record, ach.RecordLength)
	}
	return handler, contents
}

func postRaw(handler http.Handler, path, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func requireReturnEntry(t *testing.T, file *ach.File, individualName string) {
	t.Helper()

	require.NotNil(t, file)
	require.Len(t, file.Batches, 1)
	entries := file.Batches[0].GetEntries()
	require.Len(t, entries, 1)
	require.Equal(t, individualName, entries[0].IndividualNameField()[:len(individualName)])
	require.Equal(t, latin1Trace, entries[0].TraceNumber)
	require.NotNil(t, entries[0].Addenda99)
	require.Equal(t, "R01", entries[0].Addenda99.ReturnCode)
}

func TestFiles__RawContentsRoundTrip(t *testing.T) {
	handler, contents := getReturnContents(t, latin1Name)
	require.Contains(t, string(contents), "REN\xc9\xa0EXAMPLE")

	cases := []struct {
		name, path, contentType string
	}{
		{"create", "/files/copy", latin1ContentType},
		{"create new", "/files/copy-new/new", latin1ContentType},
		{"lowercase quoted charset", "/files/copy-quoted", `text/plain; charset="iso-8859-1"`},
		{"charset alias", "/files/copy-alias", "text/plain; charset=latin1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postRaw(handler, tc.path, tc.contentType, contents)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())

			var resp struct {
				File *ach.File `json:"file"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			requireReturnEntry(t, resp.File, latin1Name)
		})
	}

	t.Run("segment", func(t *testing.T) {
		w := postRaw(handler, "/segment", latin1ContentType, contents)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var resp struct {
			DebitFile *ach.File `json:"debitFile"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		requireReturnEntry(t, resp.DebitFile, latin1Name)
	})
}

func TestFiles__RawCharset(t *testing.T) {
	toUTF8 := func(t *testing.T, contents []byte) []byte {
		t.Helper()
		out, err := charmap.ISO8859_1.NewDecoder().Bytes(contents)
		require.NoError(t, err)
		return out
	}

	cases := []struct {
		name        string
		contentType string
		stored      string // name in the file that the server writes as ISO-8859-1
		utf8Body    bool   // send the contents as UTF-8
		status      int
		expected    string
	}{
		// The request charset picks the decoder.
		{name: "utf-8", contentType: "text/plain; charset=utf-8", stored: latin1Name, utf8Body: true, status: http.StatusOK, expected: latin1Name},
		{name: "windows-1252", contentType: "text/plain; charset=windows-1252", stored: latin1Name, status: http.StatusOK, expected: latin1Name},
		{name: "wrong charset", contentType: "text/plain; charset=utf-8", stored: latin1Name, status: http.StatusBadRequest},

		// The server detects the encoding when there is no usable charset.
		{name: "no header, single byte", stored: "REN\u00c9 EXAMPLE", status: http.StatusOK, expected: "REN\u00c9 EXAMPLE"},
		{name: "no header, UTF-8", stored: "REN\u00c9 EXAMPLE", utf8Body: true, status: http.StatusOK, expected: "REN\u00c9 EXAMPLE"},
		{name: "no charset, single byte", contentType: "text/plain", stored: "REN\u00c9 EXAMPLE", status: http.StatusOK, expected: "REN\u00c9 EXAMPLE"},
		{name: "no charset, UTF-8", contentType: "text/plain", stored: "REN\u00c9 EXAMPLE", utf8Body: true, status: http.StatusOK, expected: "REN\u00c9 EXAMPLE"},
		{name: "unknown charset", contentType: "text/plain; charset=unknown", stored: "REN\u00c9 EXAMPLE", utf8Body: true, status: http.StatusOK, expected: "REN\u00c9 EXAMPLE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, body := getReturnContents(t, tc.stored)
			if tc.utf8Body {
				body = toUTF8(t, body)
			}

			w := postRaw(handler, "/files/copy", tc.contentType, body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status != http.StatusOK {
				return
			}

			var resp struct {
				File *ach.File `json:"file"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			requireReturnEntry(t, resp.File, tc.expected)
		})
	}

	// ISO-8859-1 and windows-1252 differ for bytes 0x80 to 0x9F.
	for contentType, expected := range map[string]string{
		latin1ContentType:                  "REN\u0093 EXAMPLE",
		"text/plain; charset=windows-1252": "REN\u201c EXAMPLE",
	} {
		t.Run("0x93 with "+contentType, func(t *testing.T) {
			handler, body := getReturnContents(t, latin1Name)
			body = bytes.Replace(body, []byte("\xc9\xa0"), []byte("\x93 "), 1)

			w := postRaw(handler, "/files/copy?allowSpecialCharacters=true", contentType, body)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())

			var resp struct {
				File *ach.File `json:"file"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			requireReturnEntry(t, resp.File, expected)
		})
	}

	t.Run("JSON ignores the charset", func(t *testing.T) {
		body, err := json.Marshal(mockReturnFile(t, latin1Name))
		require.NoError(t, err)

		handler, _ := getReturnContents(t, latin1Name)
		w := postRaw(handler, "/files/create", "application/json; charset=ISO-8859-1", bytes.Replace(body, []byte(`"id":"return"`), []byte(`"id":"json"`), 1))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var resp struct {
			File *ach.File `json:"file"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		requireReturnEntry(t, resp.File, latin1Name)
	})
}
