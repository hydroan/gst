package controller

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
	"github.com/stretchr/testify/require"
)

// The services of the export tests register here: the registry is closed once
// the framework bootstraps, the way it is for a project, whose generated code
// registers its services from an init function too. A test asserting the state
// of its service resets that state first.
func init() {
	service.RegisterInstance[*exportVirtualSample, *exportVirtualSample, *exportVirtualSample](apiaction.Export, "test/export_virtual_samples/export", exportVirtualSampleSvc)
	service.RegisterInstance[*exportFormatSample, *exportFormatSample, *exportFormatSample](apiaction.Export, "test/export_format_samples/export", exportFormatSampleSvc)
}

// The download names and MIME types of the two export formats, as the
// attachments carry them.
const (
	xlsxTestName = "exported.xlsx"
	xlsxTestMIME = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	csvTestName  = "exported.csv"
	csvTestMIME  = "text/csv; charset=utf-8"
)

// TestResolveExportFormatTakesTheQueryOrSniffsTheBytes pins how an export's
// format is chosen: a valid _format wins over the bytes, and an empty or
// unknown one leaves them to tell, an xlsx workbook resolving to xlsx and
// anything else to csv.
func TestResolveExportFormatTakesTheQueryOrSniffsTheBytes(t *testing.T) {
	xlsxBytes := minimalXLSX(t)
	csvBytes := append([]byte{0xEF, 0xBB, 0xBF}, []byte("名称,编号\n样例1,r1\n")...)

	tests := []struct {
		name        string
		queryFormat string
		data        []byte
		want        string
	}{
		{"query_xlsx_wins_over_bytes", "xlsx", csvBytes, "xlsx"},
		{"query_csv_wins_over_bytes", "csv", xlsxBytes, "csv"},
		{"empty_query_sniffs_xlsx_bytes", "", xlsxBytes, "xlsx"},
		{"empty_query_sniffs_csv_bytes", "", csvBytes, "csv"},
		{"unknown_query_sniffs_xlsx_bytes", "pdf", xlsxBytes, "xlsx"},
		{"unknown_query_sniffs_csv_bytes", "pdf", csvBytes, "csv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveExportFormat(tt.queryFormat, tt.data); got != tt.want {
				t.Errorf("resolveExportFormat(%q, ...) = %q, want %q", tt.queryFormat, got, tt.want)
			}
		})
	}
}

// minimalXLSX builds a tiny valid xlsx workbook so filetype detection
// reports xlsx.
func minimalXLSX(t *testing.T) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	entries := []struct{ name, body string }{
		{"[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`},
		{"xl/workbook.xml", `<?xml version="1.0"?><workbook/>`},
	}
	for _, e := range entries {
		w, err := zw.Create(e.name)
		require.NoError(t, err)
		_, err = w.Write([]byte(e.body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// TestExportAttachmentNamesTheFileOfTheFormat pins the download name and
// MIME type each export format answers with, xlsx's for an empty or unknown
// format.
func TestExportAttachmentNamesTheFileOfTheFormat(t *testing.T) {
	tests := []struct {
		name         string
		format       string
		wantFilename string
		wantType     string
	}{
		{"xlsx", "xlsx", xlsxTestName, xlsxTestMIME},
		{"csv", "csv", csvTestName, csvTestMIME},
		{"empty_defaults_to_xlsx", "", xlsxTestName, xlsxTestMIME},
		{"unknown_defaults_to_xlsx", "pdf", xlsxTestName, xlsxTestMIME},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotFilename, gotType := exportAttachment(tt.format)
			if gotFilename != tt.wantFilename {
				t.Errorf("filename = %q, want %q", gotFilename, tt.wantFilename)
			}
			if gotType != tt.wantType {
				t.Errorf("contentType = %q, want %q", gotType, tt.wantType)
			}
		})
	}
}

// exportVirtualSample mirrors a virtual resource: query fields and the Empty
// marker, but no table behind it.
type exportVirtualSample struct {
	Name string `json:"name,omitempty" query:"name"`

	model.Query
	model.Empty
}

// exportVirtualSampleService is the exporter a virtual resource registers: it
// builds the export bytes itself and never receives controller-listed rows.
type exportVirtualSampleService struct {
	service.Base[*exportVirtualSample, *exportVirtualSample, *exportVirtualSample]

	gotModels int
}

// exportVirtualSampleSvc is the one exportVirtualSampleService the export
// test registers, whatever the number of its runs.
var exportVirtualSampleSvc = &exportVirtualSampleService{}

func (s *exportVirtualSampleService) Export(_ *gst.ServiceContext, ms ...*exportVirtualSample) ([]byte, error) {
	s.gotModels = len(ms)
	return []byte("name\nsample\n"), nil
}

// TestExportHandlerVirtualModelSkipsListing pins that a virtual model, which
// has no table behind it, is exported by its service alone: the handler
// lists nothing and reads no cap on the records, not even one that is no
// integer, and the exporter receives no rows. The paging parameters are
// refused before the service runs, as for any export.
func TestExportHandlerVirtualModelSkipsListing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// A virtual model has no table, so the handler must never reach the
	// controller-side listing.
	const route = "test/export_virtual_samples/export"
	svc := exportVirtualSampleSvc
	svc.gotModels = 0

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/"+route+"?name=sample&_limit=abc", nil)

	handler := ExportHandler[*exportVirtualSample, *exportVirtualSample, *exportVirtualSample](
		&gst.ControllerConfig[*exportVirtualSample]{Route: route},
	)
	handler(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "name\nsample\n", rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Disposition"), csvTestName,
		"non-xlsx bytes must resolve to the csv attachment")
	require.Zero(t, svc.gotModels, "a virtual model export must not receive controller-listed rows")

	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/"+route+"?_page=2", nil)
	handler(c)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

// exportFormatSample is a plain table-backed resource for pinning that the
// export controller keeps its own gst.QueryFormat parameter away from the
// model bind, which rejects unknown keys.
type exportFormatSample struct {
	Name string `json:"name,omitempty" query:"name"`

	model.Query
	model.Base
}

// exportFormatSampleService stops the request deliberately at the Filter step,
// so the test needs no database: reaching Filter proves the query bind
// accepted the request.
type exportFormatSampleService struct {
	service.Base[*exportFormatSample, *exportFormatSample, *exportFormatSample]

	filterReached bool
}

// exportFormatSampleSvc is the one exportFormatSampleService the export test
// registers, whatever the number of its runs.
var exportFormatSampleSvc = &exportFormatSampleService{}

func (s *exportFormatSampleService) Filter(_ *gst.ServiceContext, m *exportFormatSample,
	opts gst.QueryOptions,
) (*exportFormatSample, gst.QueryOptions, error) {
	s.filterReached = true
	return m, opts, errors.New("stop before the database stage")
}

// TestExportHandlerKeepsItsOwnParamsFromModelBind pins that _format and
// _limit, the export controller's own parameters, never reach the bind of the
// model, which refuses a key the model does not declare.
func TestExportHandlerKeepsItsOwnParamsFromModelBind(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const route = "test/export_format_samples/export"
	svc := exportFormatSampleSvc
	svc.filterReached = false

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/"+route+"?name=sample&_format=csv&_limit=10", nil)

	handler := ExportHandler[*exportFormatSample, *exportFormatSample, *exportFormatSample](
		&gst.ControllerConfig[*exportFormatSample]{Route: route},
	)
	handler(c)

	require.True(t, svc.filterReached,
		"_format and _limit are the export controller's own parameters and must not reach the model bind")
}
