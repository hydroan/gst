package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	ginjson "github.com/gin-gonic/gin/codec/json"
	"github.com/go-playground/validator/v10"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/datatypes"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/testutil/swap"
	"github.com/stretchr/testify/require"
)

// normalizeProbeRoutes are the routes the tests of the probe take one each, so
// that each test observes exactly what its own service receives. The services
// register from an init function: the registry is closed once the framework
// bootstraps, the way it is for a project, whose generated code registers its
// services from an init function too.
var normalizeProbeRoutes = []string{
	"normalize-null-body-probes",
	"normalize-null-item-probes",
	"normalize-trailing-content-probes",
	"normalize-trailing-space-probes",
	"bind-error-field-probes",
	"bind-error-syntax-probes",
}

func init() {
	for _, route := range normalizeProbeRoutes {
		service.RegisterInstance[*normalizeProbeModel, *normalizeProbeReq, *normalizeProbeRsp](apiaction.Create, route, &normalizeProbeService{})
	}
}

// normalizeProbeModel is the model fixture of the request-normalization tests.
type normalizeProbeModel struct {
	model.Base
}

type normalizeProbeItem struct {
	Name string `json:"name"`
}

type normalizeProbeReq struct {
	Items []*normalizeProbeItem `json:"items"`
}

// normalizeProbeRsp reports what the service actually observed, so the tests
// can assert on the request shape after controller-side normalization.
type normalizeProbeRsp struct {
	GotNilRequest bool `json:"got_nil_request"`
	ItemCount     int  `json:"item_count"`
	GotNilItem    bool `json:"got_nil_item"`
}

type normalizeProbeService struct {
	service.Base[*normalizeProbeModel, *normalizeProbeReq, *normalizeProbeRsp]
}

func (s *normalizeProbeService) Create(_ *gst.ServiceContext, req *normalizeProbeReq) (*normalizeProbeRsp, error) {
	if req == nil {
		return &normalizeProbeRsp{GotNilRequest: true}, nil
	}
	rsp := &normalizeProbeRsp{ItemCount: len(req.Items)}
	for _, item := range req.Items {
		if item == nil {
			rsp.GotNilItem = true
		}
	}
	return rsp, nil
}

// TestCreateHandlerRestoresNullBodyRequest guards the nil-request contract: a
// literal JSON null body unmarshals into a nil pointer without any binding
// error, and the service must still receive a usable zero-value request.
func TestCreateHandlerRestoresNullBodyRequest(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "normalize-null-body-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/normalize-null-body-probes", strings.NewReader(`null`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.NotContains(t, recorder.Body.String(), `"got_nil_request":true`,
		"a JSON null body must reach the service as a zero-value request, not nil")
}

// TestCreateHandlerCompactsNullSliceEntries guards the nil-element contract:
// null entries inside a JSON array must be compacted away before the request
// reaches the service.
func TestCreateHandlerCompactsNullSliceEntries(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "normalize-null-item-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/normalize-null-item-probes",
		strings.NewReader(`{"items":[null,{"name":"first"},null,{"name":"second"}]}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"item_count":2`,
		"null entries must be removed while real items survive")
	require.NotContains(t, recorder.Body.String(), `"got_nil_item":true`,
		"the service must never observe a nil slice element")
}

// TestCreateHandlerRejectsTrailingContentAfterJSONBody pins where a request
// body ends: it must be one JSON value and nothing after it. Reading the body
// as a stream stops at the first value and drops whatever follows, so a second
// document — or the tail of a retry appended to the first — would bind as if
// the body had been clean.
func TestCreateHandlerRejectsTrailingContentAfterJSONBody(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "normalize-trailing-content-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/normalize-trailing-content-probes",
		strings.NewReader(`{"items":[{"name":"first"}]} {"items":[{"name":"second"}]}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code,
		"a body carrying more than one JSON value must be refused, not bound from the first one")
}

// TestCreateHandlerAcceptsTrailingWhitespace keeps the rule above from
// overreaching: whitespace after the body is not content, and bodies written
// with a trailing newline are ordinary.
func TestCreateHandlerAcceptsTrailingWhitespace(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "normalize-trailing-space-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/normalize-trailing-space-probes",
		strings.NewReader("{\"items\":[{\"name\":\"first\"}]}\n  "))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"item_count":1`)
}

// TestCreateHandlerBindFailureNamesOffendingField pins the response envelope
// of a type-mismatch bind failure: a stable message naming the offending field
// through its JSON path, never the decoder's own text with Go struct and
// package internals.
func TestCreateHandlerBindFailureNamesOffendingField(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "bind-error-field-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/bind-error-field-probes", strings.NewReader(`{"items":3}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"invalid value for field 'items'"`,
		"a bind failure must render the stable client-safe message, not the raw decoder error")
}

// TestCreateHandlerBindFailureOnMalformedJSON pins the response envelope of a
// syntactically broken body: the generic not-valid-JSON message, with the
// decoder's position details kept for logs only.
func TestCreateHandlerBindFailureOnMalformedJSON(t *testing.T) {
	engine := newNormalizeProbeEngine(t, "bind-error-syntax-probes")

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/bind-error-syntax-probes", strings.NewReader(`{"items":`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"request body is not valid JSON"`,
		"a malformed body must render the stable client-safe message, not the raw decoder error")
}

// TestCreateHandlerRequiresBodyOnModelPath pins the model-path create
// contract: creating a resource requires a body, so an absent one renders the
// stable required-body rejection instead of a success without a row. The
// delegation path keeps tolerating an empty body — action endpoints without a
// payload live there, pinned by TestCreateHandlerRestoresNullBodyRequest.
func TestCreateHandlerRequiresBodyOnModelPath(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.POST("/required-body-create-probes",
		CreateHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/required-body-create-probes", nil)
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"request body is required"`,
		"an absent body must be refused, not answered as an empty success")
}

// TestUpdateHandlerRequiresBody pins the model-path full update contract: an
// absent request body renders the stable required-body message instead of the
// bare io.EOF text.
func TestUpdateHandlerRequiresBody(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.PUT("/required-body-probes/:id",
		UpdateHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel](
			&gst.ControllerConfig[*normalizeProbeModel]{Route: "required-body-probes", ParamName: "id"},
		))

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/required-body-probes/sample-id", nil)
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"request body is required"`,
		"an absent body must render the stable message, not the bare io.EOF text")
}

// TestBatchHandlersRequireABodyAndEntries pins the model-path batch contract:
// a batch request carries what it acts on. One without a body, or whose body
// is a literal null, is refused for the body it lacks, with the message a
// single-resource write refuses it with; one whose items, the ids of a batch
// delete, are absent, null or empty, and one whose items are all null, is
// refused for the entries it lacks, instead of answered as a success that
// acted on nothing. A null among the ids of a batch delete is an empty id,
// refused as the defective id it is.
func TestBatchHandlersRequireABodyAndEntries(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.POST("/required-batch-probes/batch",
		CreateManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())
	engine.PUT("/required-batch-probes/batch",
		UpdateManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())
	engine.PATCH("/required-batch-probes/batch",
		PatchManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())
	engine.DELETE("/required-batch-probes/batch",
		DeleteManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())

	const noBody, noItems, noIDs = "request body is required", "items is required", "ids is required"
	tests := []struct {
		name   string
		method string
		body   string
		msg    string
	}{
		{name: "create without a body", method: http.MethodPost, body: ``, msg: noBody},
		{name: "create with a null body", method: http.MethodPost, body: `null`, msg: noBody},
		{name: "create without items", method: http.MethodPost, body: `{}`, msg: noItems},
		{name: "create with null items", method: http.MethodPost, body: `{"items":null}`, msg: noItems},
		{name: "create with empty items", method: http.MethodPost, body: `{"items":[]}`, msg: noItems},
		{name: "create with items all null", method: http.MethodPost, body: `{"items":[null]}`, msg: noItems},
		{name: "update without a body", method: http.MethodPut, body: ``, msg: noBody},
		{name: "update with a null body", method: http.MethodPut, body: `null`, msg: noBody},
		{name: "update without items", method: http.MethodPut, body: `{}`, msg: noItems},
		{name: "update with null items", method: http.MethodPut, body: `{"items":null}`, msg: noItems},
		{name: "update with empty items", method: http.MethodPut, body: `{"items":[]}`, msg: noItems},
		{name: "update with items all null", method: http.MethodPut, body: `{"items":[null]}`, msg: noItems},
		{name: "patch without a body", method: http.MethodPatch, body: ``, msg: noBody},
		{name: "patch with a null body", method: http.MethodPatch, body: `null`, msg: noBody},
		{name: "patch without items", method: http.MethodPatch, body: `{}`, msg: noItems},
		{name: "patch with null items", method: http.MethodPatch, body: `{"items":null}`, msg: noItems},
		{name: "patch with empty items", method: http.MethodPatch, body: `{"items":[]}`, msg: noItems},
		{name: "patch with items all null", method: http.MethodPatch, body: `{"items":[null]}`, msg: noItems},
		{name: "delete without a body", method: http.MethodDelete, body: ``, msg: noBody},
		{name: "delete with a null body", method: http.MethodDelete, body: `null`, msg: noBody},
		{name: "delete without ids", method: http.MethodDelete, body: `{}`, msg: noIDs},
		{name: "delete with null ids", method: http.MethodDelete, body: `{"ids":null}`, msg: noIDs},
		{name: "delete with empty ids", method: http.MethodDelete, body: `{"ids":[]}`, msg: noIDs},
		{name: "delete with a null id", method: http.MethodDelete, body: `{"ids":[null]}`, msg: invalidArgumentMsg},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, "/required-batch-probes/batch", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			engine.ServeHTTP(recorder, req)

			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Contains(t, recorder.Body.String(), `"msg":"`+tt.msg+`"`)
		})
	}
}

// TestDeleteManyHandlerBindFailureRendersClientSafeMessage pins the model-path
// batch-delete bind failure to the ordinary invalid-parameter envelope: the
// envelope renders the bind error the handler checked, so a body that fails
// to bind answers 400.
func TestDeleteManyHandlerBindFailureRendersClientSafeMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.DELETE("/bind-error-delete-probes/batch",
		DeleteManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/bind-error-delete-probes/batch", strings.NewReader(`{"ids":3}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"invalid value for field 'ids'"`)
}

// TestUpdateManyHandlerBindFailureAnswersTheFieldRefused pins the answer of
// a model-path bind failure: 400 with the message naming the field refused,
// as the create and update handlers of a single resource answer it.
func TestUpdateManyHandlerBindFailureAnswersTheFieldRefused(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.PUT("/bind-error-update-probes/batch",
		UpdateManyHandler[*normalizeProbeModel, *normalizeProbeModel, *normalizeProbeModel]())

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/bind-error-update-probes/batch", strings.NewReader(`{"items":3}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"msg":"invalid value for field 'items'"`,
		"a bind failure must name the field refused, not answer as the server's own failure")
}

// validatedProbe carries the binding tags the field-naming tests break: a
// required name, and a required city inside a nested address.
type validatedProbe struct {
	Name    string `json:"name" binding:"required"`
	Address struct {
		City string `json:"city" binding:"required"`
	} `json:"address"`
}

// TestClientSafeBindErrorNamesTheFieldsTheValidatorRefused pins the answer
// to a request the validator refused: 400 with a sentence per field, the
// field named by its JSON key path and the sentences joined by a semicolon,
// each violation readable on the error for the gRPC details, and the item
// of a batch named in front of the field when the item is validated on its
// own.
func TestClientSafeBindErrorNamesTheFieldsTheValidatorRefused(t *testing.T) {
	refused := validateRequest(&validatedProbe{})
	require.Error(t, refused)

	wrapped := clientSafeBindError(refused)
	var serviceErr *gst.Error
	require.ErrorAs(t, wrapped, &serviceErr)
	require.Equal(t, http.StatusBadRequest, serviceErr.Status())
	require.Equal(t, "name is a required field; address.city is a required field", serviceErr.Msg())
	require.Equal(t, []gst.FieldViolation{
		{Field: "name", Description: "name is a required field"},
		{Field: "address.city", Description: "address.city is a required field"},
	}, gst.FieldViolations(serviceErr))
	var cause, direct validator.ValidationErrors
	require.ErrorAs(t, wrapped, &cause, "the validator's error travels as the cause")
	require.ErrorAs(t, refused, &direct)
	require.Equal(t, direct, cause)

	require.ErrorAs(t, clientSafeItemBindError(1, refused), &serviceErr)
	require.Equal(t, "items[1].name is a required field; items[1].address.city is a required field", serviceErr.Msg())
	require.Equal(t, "items[1].name", gst.FieldViolations(serviceErr)[0].Field)
}

// untranslatedProbe carries rules the validator has no English sentence for:
// hostname and oneofci are two of its own without one, gstprobe is a rule
// a project registers.
type untranslatedProbe struct {
	Host    string `json:"host" binding:"hostname"`
	Address struct {
		Zip string `json:"zip" binding:"hostname"`
	} `json:"address"`
	Tag string `json:"tag" binding:"oneofci=ab"`
	Own string `json:"own" binding:"gstprobe"`
}

// TestClientSafeBindErrorSpeaksOfTheRuleWithoutATranslation pins the sentence
// of a field refused by a rule the validator has no English sentence for,
// one of its own or one a project registered: the field's path and the rule,
// with its parameter when it has one, and nothing of the validator's own
// text, which names the Go type of the request.
func TestClientSafeBindErrorSpeaksOfTheRuleWithoutATranslation(t *testing.T) {
	require.NoError(t, validatorEngine.RegisterValidation("gstprobe", func(validator.FieldLevel) bool { return false }))
	refused := validateRequest(&untranslatedProbe{})
	require.Error(t, refused)

	var serviceErr *gst.Error
	require.ErrorAs(t, clientSafeBindError(refused), &serviceErr)
	require.Equal(t, []gst.FieldViolation{
		{Field: "host", Description: "host failed the hostname check"},
		{Field: "address.zip", Description: "address.zip failed the hostname check"},
		{Field: "tag", Description: "tag failed the oneofci=ab check"},
		{Field: "own", Description: "own failed the gstprobe check"},
	}, gst.FieldViolations(serviceErr))
	require.NotContains(t, serviceErr.Msg(), "Key:")
	require.NotContains(t, serviceErr.Msg(), "untranslatedProbe")
}

// partlyTranslatedProbe carries rules the validator words in every language
// the framework speaks, gte and min, the latter with a count of one, which a
// language words by its own plural forms, one it words in English alone,
// fqdn, one it words in no language, hostname, and one it words in English
// and in the simplified script and not in the traditional one, startswith.
type partlyTranslatedProbe struct {
	Rank int      `json:"rank" binding:"gte=1"`
	Tags []string `json:"tags" binding:"min=1"`
	Site string   `json:"site" binding:"fqdn"`
	Host string   `json:"host" binding:"hostname"`
	Code string   `json:"code" binding:"startswith=ab"`
}

// TestClientSafeBindErrorSpeaksTheLanguageOfTheProcess pins the sentences of
// the fields the validator refused in a process answering in Chinese: the
// validator's own Chinese sentence for a rule it has one for, worded by the
// plural forms of Chinese, with the path of the field in place of its bare
// name, the item of a batch in front; and,
// for a rule it has none for in that language, whether it words the rule in
// English or in no language, the path and the rule in the framework's own
// sentence, translated. In English each rule the validator words keeps the
// validator's sentence, and a process answering in the traditional script is
// answered the same two ways in that script, by the validator's sentences of
// it where it has one.
func TestClientSafeBindErrorSpeaksTheLanguageOfTheProcess(t *testing.T) {
	refused := validateRequest(&partlyTranslatedProbe{Site: "no host", Host: "no host"})
	require.Error(t, refused)

	var serviceErr *gst.Error
	require.ErrorAs(t, clientSafeBindError(refused), &serviceErr)
	require.Equal(t, []gst.FieldViolation{
		{Field: "rank", Description: "rank must be 1 or greater"},
		{Field: "tags", Description: "tags must contain at least 1 item"},
		{Field: "site", Description: "site must be a valid FQDN"},
		{Field: "host", Description: "host failed the hostname check"},
		{Field: "code", Description: "code must start with 'ab'"},
	}, gst.FieldViolations(serviceErr))

	require.NoError(t, i18n.SetLanguage(i18n.Chinese))
	t.Cleanup(func() { require.NoError(t, i18n.SetLanguage(i18n.English)) })

	require.ErrorAs(t, clientSafeBindError(refused), &serviceErr)
	require.Equal(t, "rank必须大于或等于1; tags必须至少包含1项; site未通过fqdn校验; host未通过hostname校验; code必须以文本'ab'开头", serviceErr.Msg())
	require.Equal(t, []gst.FieldViolation{
		{Field: "rank", Description: "rank必须大于或等于1"},
		{Field: "tags", Description: "tags必须至少包含1项"},
		{Field: "site", Description: "site未通过fqdn校验"},
		{Field: "host", Description: "host未通过hostname校验"},
		{Field: "code", Description: "code必须以文本'ab'开头"},
	}, gst.FieldViolations(serviceErr))

	require.ErrorAs(t, clientSafeItemBindError(1, validateRequest(&validatedProbe{})), &serviceErr)
	require.Equal(t, "items[1].name为必填字段; items[1].address.city为必填字段", serviceErr.Msg())
	require.Equal(t, []gst.FieldViolation{
		{Field: "items[1].name", Description: "items[1].name为必填字段"},
		{Field: "items[1].address.city", Description: "items[1].address.city为必填字段"},
	}, gst.FieldViolations(serviceErr))

	require.NoError(t, i18n.SetLanguage(i18n.TraditionalChinese))

	require.ErrorAs(t, clientSafeBindError(refused), &serviceErr)
	require.Equal(t, "rank必須大於或等於1; tags必須至少包含1項; site未通過fqdn驗證; host未通過hostname驗證; code未通過startswith=ab驗證", serviceErr.Msg())
	require.Equal(t, []gst.FieldViolation{
		{Field: "rank", Description: "rank必須大於或等於1"},
		{Field: "tags", Description: "tags必須至少包含1項"},
		{Field: "site", Description: "site未通過fqdn驗證"},
		{Field: "host", Description: "host未通過hostname驗證"},
		{Field: "code", Description: "code未通過startswith=ab驗證"},
	}, gst.FieldViolations(serviceErr))
}

// probeAudit, probeTaggedAudit and probeNamedAudit are the structs
// jsonPathProbe holds in the ways a request struct holds one; ProbeCode is
// the string it embeds.
type (
	probeAudit struct {
		Reviewer string `json:"reviewer" binding:"required"`
	}
	probeTaggedAudit struct {
		Signer string `json:"signer" binding:"required"`
	}
	probeNamedAudit struct {
		Approver string `json:"approver" binding:"required"`
	}
	ProbeCode string
)

// jsonPathProbe holds a struct in each way JSON names, or does not name,
// the level: embedded without a name, whose fields JSON promotes; embedded
// under a name; a named field; a named field without a json tag, which
// JSON names after the field; and the items of a slice. It embeds a string
// too, which JSON names after its type, as a field of its own.
type jsonPathProbe struct {
	probeAudit
	probeTaggedAudit `json:"audit"`
	ProbeCode        `binding:"required"`
	Named            probeNamedAudit `json:"named"`
	Plain            probeNamedAudit
	Items            []probeAudit `json:"items" binding:"dive"`
	Name             string       `json:"name" binding:"required"`
}

// TestClientSafeBindErrorNamesTheFieldsByTheirJSONPath pins that a field is
// named by the path the client sent it under: an embedded struct without a
// name of its own is no level of the path, since JSON promotes its fields,
// where an embedded struct under a name, a named field and a field without
// a json tag each are, under their JSON name, and the items of a slice by
// their index; an embedded value that is no struct is a field under its
// type's name, since JSON promotes nothing of it.
func TestClientSafeBindErrorNamesTheFieldsByTheirJSONPath(t *testing.T) {
	refused := validateRequest(&jsonPathProbe{Items: []probeAudit{{}, {}}})
	require.Error(t, refused)

	var serviceErr *gst.Error
	require.ErrorAs(t, clientSafeBindError(refused), &serviceErr)
	fields := make([]string, 0, len(gst.FieldViolations(serviceErr)))
	for _, v := range gst.FieldViolations(serviceErr) {
		fields = append(fields, v.Field)
	}
	require.Equal(t, []string{"reviewer", "audit.signer", "ProbeCode", "named.approver", "Plain.approver", "items[0].reviewer", "items[1].reviewer", "name"}, fields)
	require.Equal(t, "reviewer is a required field", gst.FieldViolations(serviceErr)[0].Description)
	require.Equal(t, "ProbeCode is a required field", gst.FieldViolations(serviceErr)[2].Description)
}

// TestBindJSONRequestHonorsDisabledValidator pins gin's validator-disable
// convention: an application may turn validation off by setting
// binding.Validator to nil, and gin's own binding paths treat that as "skip
// validation". Binding here must do the same instead of dereferencing the
// nil interface and panicking on every request body.
func TestBindJSONRequestHonorsDisabledValidator(t *testing.T) {
	gin.SetMode(gin.TestMode)
	swap.Value(t, &binding.Validator, nil)

	req := httptest.NewRequest(http.MethodPost, "/bind-probes",
		strings.NewReader(`{"items":[{"name":"first"}]}`))
	req.Header.Set("Content-Type", "application/json")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	target := &normalizeProbeReq{}
	require.NoError(t, bindJSONRequest(c, target))
	require.Len(t, target.Items, 1)
}

// TestBindJSONRequestDecodesWithStandardLibrary pins request decoding to
// encoding/json whatever JSON codec gin was built with: the body binds as
// encoding/json binds it, and a type mismatch still names the offending field,
// which only encoding/json's error type carries.
func TestBindJSONRequestDecodesWithStandardLibrary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	swap.Value(t, &ginjson.API, ginjson.Core(swappedGinCodec{}))

	bind := func(body string) (*normalizeProbeReq, error) {
		req := httptest.NewRequest(http.MethodPost, "/bind-probes", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		target := &normalizeProbeReq{}
		return target, bindJSONRequest(c, target)
	}

	target, err := bind(`{"items":[{"name":"first"}]}`)
	require.NoError(t, err)
	require.Len(t, target.Items, 1)

	_, err = bind(`{"items":3}`)
	var serviceErr *gst.Error
	require.ErrorAs(t, err, &serviceErr)
	require.Equal(t, "invalid value for field 'items'", serviceErr.Msg())
}

// swappedGinCodec stands in for the codec gin compiles in under the jsoniter,
// go_json or sonic build tags: decoding through it fails recognizably, and the
// methods it leaves to the nil embedded Core panic when called.
type swappedGinCodec struct{ ginjson.Core }

func (swappedGinCodec) Unmarshal([]byte, any) error { return errors.New("swapped codec") }

// BenchmarkBindJSONRequest measures what binding one request body costs, the
// price every write endpoint pays before its service sees anything.
func BenchmarkBindJSONRequest(b *testing.B) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"items":[{"name":"first"},{"name":"second"}]}`)

	b.ReportAllocs()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/bind-probes", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req

		target := &normalizeProbeReq{}
		if err := bindJSONRequest(c, &target); err != nil {
			b.Fatal(err)
		}
	}
}

// TestDecodeJSONRequestReadsEveryTimeOfDayStrictly pins that a time of day
// is read in time.TimeOnly, a fractional second as written, wherever
// encoding/json decodes one: through a pointer, promoted from an embedded
// struct, inside a struct held by name, in a slice and in a map, under a key
// differing from its own only in case, the last of two keys naming one field
// winning; a null leaves the field as it is, a pointer nil, and a value in
// another form or of another JSON type is refused under the path the decoder
// reports for it.
func TestDecodeJSONRequestReadsEveryTimeOfDayStrictly(t *testing.T) {
	type promoted struct {
		Closes datatypes.TimeOfDay `json:"closes"`
	}
	type window struct {
		Opens datatypes.TimeOfDay `json:"opens"`
	}
	type holder struct {
		promoted
		Clock  *datatypes.TimeOfDay           `json:"clock"`
		Window window                         `json:"window"`
		Slots  []datatypes.TimeOfDay          `json:"slots"`
		ByName map[string]datatypes.TimeOfDay `json:"by_name"`
	}
	gin.SetMode(gin.TestMode)
	decode := decodeBody[holder]

	got, err := decode(`{"closes":"18:00:00.25","clock":"06:00:00","CLOCK":"07:00:00.5","window":{"opens":"09:00:00.75"},"slots":["10:00:00.5"],"by_name":{"a":"11:00:00.5"}}`)
	require.NoError(t, err)
	require.Equal(t, "18:00:00.250000000", got.Closes.String())
	require.Equal(t, "07:00:00.500000000", got.Clock.String())
	require.Equal(t, "09:00:00.750000000", got.Window.Opens.String())
	require.Equal(t, "10:00:00.500000000", got.Slots[0].String())
	require.Equal(t, "11:00:00.500000000", got.ByName["a"].String())

	got, err = decode(`{"clock":null,"closes":null}`)
	require.NoError(t, err)
	require.Nil(t, got.Clock)
	require.Zero(t, got.Closes)

	for body, field := range map[string]string{
		`{"window":{"opens":"9am"}}`:     "window.opens",
		`{"slots":["10:00:00","10:00"]}`: "slots[1]",
		`{"by_name":{"a":1730}}`:         "by_name.a",
		`{"closes":true}`:                "closes",
	} {
		_, err := decode(body)
		var refused *gst.Error
		require.ErrorAs(t, err, &refused, body)
		require.Equal(t, "invalid value for field '"+field+"'", refused.Msg(), body)
	}
}

// TestDecodeJSONRequestNamesTheTimeOrNumberItRefuses pins that a time.Time
// or a json.Number the body cannot hold is refused under the path the
// decoder reports for it, wherever encoding/json decodes one: through a
// pointer, promoted from an embedded struct, inside a struct held by name, in
// a slice, as the value and as the key of a map; and that a value it can hold
// decodes exactly as json.Unmarshal decodes it, a null leaving the field as it
// is and a json.Number with the string option taking a quoted number alone.
func TestDecodeJSONRequestNamesTheTimeOrNumberItRefuses(t *testing.T) {
	type promoted struct {
		Since time.Time `json:"since"`
	}
	type window struct {
		Opens time.Time   `json:"opens"`
		Cost  json.Number `json:"cost"`
	}
	type holder struct {
		promoted
		At     *time.Time             `json:"at"`
		Amount json.Number            `json:"amount"`
		Quoted json.Number            `json:"quoted,string"`
		Window window                 `json:"window"`
		Stamps []time.Time            `json:"stamps"`
		Costs  map[string]json.Number `json:"costs"`
		ByTime map[time.Time]int      `json:"by_time"`
	}
	gin.SetMode(gin.TestMode)
	decode := decodeBody[holder]

	valid := `{"since":"2026-01-02T03:04:05Z","at":"2026-01-02T03:04:05+08:00","amount":"7","quoted":"8","window":{"opens":"2026-01-02T03:04:05.5Z","cost":12.5},"stamps":["2026-01-02T03:04:05Z"],"costs":{"a":-3e2},"by_time":{"2026-01-02T03:04:05Z":1}}`
	got, err := decode(valid)
	require.NoError(t, err)
	want := &holder{}
	require.NoError(t, json.Unmarshal([]byte(valid), want))
	require.Equal(t, want, got)

	got, err = decode(`{"at":null,"amount":null}`)
	require.NoError(t, err)
	require.Nil(t, got.At)
	require.Empty(t, got.Amount)

	bare := `{"quoted":8}`
	require.Error(t, json.Unmarshal([]byte(bare), &holder{}))
	_, err = decode(bare)
	require.Error(t, err, "a json.Number with the string option takes no bare number, as json.Unmarshal does")

	for body, field := range map[string]string{
		`{"since":"yesterday"}`:                   "since",
		`{"at":"2026-01-02 03:04:05"}`:            "at",
		`{"window":{"opens":"9am"}}`:              "window.opens",
		`{"stamps":["2026-01-02T03:04:05Z","x"]}`: "stamps[1]",
		`{"by_time":{"x":1}}`:                     "by_time.x",
		`{"amount":"abc"}`:                        "amount",
		`{"window":{"cost":true}}`:                "window.cost",
		`{"costs":{"a":"abc"}}`:                   "costs.a",
	} {
		_, err := decode(body)
		var refused *gst.Error
		require.ErrorAs(t, err, &refused, body)
		require.Equal(t, "invalid value for field '"+field+"'", refused.Msg(), body)
	}
}

// decodeBody decodes body into a new T through decodeJSONRequest, as a
// handler binding a request body decodes it.
func decodeBody[T any](body string) (*T, error) {
	req := httptest.NewRequest(http.MethodPost, "/decode-probes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	target := new(T)
	return target, decodeJSONRequest(c, target)
}

// TestClientSafeBindErrorAnswersEachDecoderErrorStably pins the translation
// table of body decoding failures: one stable client-safe message per
// decoder error kind, a field inside a batch item named as the contract
// spells it, items[1].rank, with the original error preserved as the cause
// so logs keep the full decoder text.
func TestClientSafeBindErrorAnswersEachDecoderErrorStably(t *testing.T) {
	// batchProbe carries an integer narrower than a JSON number inside its
	// items, for a value a field of an item cannot hold.
	type batchProbe struct {
		Items []struct {
			Rank int8 `json:"rank"`
		} `json:"items"`
	}
	tests := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{"type_mismatch_names_the_field", json.Unmarshal([]byte(`{"items":3}`), &normalizeProbeReq{}), "invalid value for field 'items'"},
		{"type_mismatch_inside_an_item_names_the_item", json.Unmarshal([]byte(`{"items":[{"rank":1},{"rank":300}]}`), &batchProbe{}), "invalid value for field 'items[1].rank'"},
		{"top-level_type_mismatch_has_no_field", json.Unmarshal([]byte(`[1]`), &normalizeProbeReq{}), "request body has an unexpected JSON type"},
		{"malformed_body", json.Unmarshal([]byte(`{`), &normalizeProbeReq{}), "request body is not valid JSON"},
		{"other_errors_fall_back_to_the_generic_message", errors.New("read failed"), "invalid request body"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapped := clientSafeBindError(tt.err)

			var serviceErr *gst.Error
			require.ErrorAs(t, wrapped, &serviceErr)
			require.Equal(t, tt.wantMsg, serviceErr.Msg())
			require.Equal(t, http.StatusBadRequest, serviceErr.Status())
			require.ErrorIs(t, wrapped, tt.err, "the original error must survive as the cause")
			require.Contains(t, wrapped.Error(), tt.err.Error(), "logs must keep the full decoder text")
		})
	}
}

// TestDecodeJSONRequestRefusesAnUnreadableBodyClientSafely pins that a body
// failing to read is refused with the client-safe message of a bind failure,
// the read error kept as the cause, whatever the error says: a malformed
// chunk or a timeout naming the addresses of the connection never reaches
// the envelope.
func TestDecodeJSONRequestRefusesAnUnreadableBodyClientSafely(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readErr := errors.New("invalid byte in chunk length")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/samples", iotest.ErrReader(readErr))

	err := decodeJSONRequest(c, &normalizeProbeReq{})

	var serviceErr *gst.Error
	require.ErrorAs(t, err, &serviceErr)
	require.Equal(t, "invalid request body", serviceErr.Msg())
	require.Equal(t, http.StatusBadRequest, serviceErr.Status())
	require.ErrorIs(t, err, readErr, "the read error survives as the cause")
}

// newNormalizeProbeEngine serves the probe on route, one of
// normalizeProbeRoutes, in a fresh engine.
func newNormalizeProbeEngine(t *testing.T, route string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.POST("/"+route, CreateHandler[*normalizeProbeModel, *normalizeProbeReq, *normalizeProbeRsp](&gst.ControllerConfig[*normalizeProbeModel]{Route: route}))
	return engine
}
