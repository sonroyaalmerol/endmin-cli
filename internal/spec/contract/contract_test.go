package contract_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
)

type finding struct {
	Path    string `json:"path" desc:"file the finding is in"`
	Line    int    `json:"line,omitempty"`
	Problem string `json:"problem"`
}

type verdict struct {
	Verdict  string    `json:"verdict" enum:"approve,changes,blocked"`
	Findings []finding `json:"findings"`
}

type tree struct {
	Name     string `json:"name"`
	Children []tree `json:"children,omitempty"`
}

type tagged struct {
	Tags []string `json:"tags" enum:"a,b"`
}

type leveled struct {
	Level int `json:"level" enum:"1,2"`
}

type Embedded struct {
	ID string `json:"embeddedKey"`
}

type embedded struct {
	Embedded
	Name string `json:"name"`
}

type Base struct {
	ID string `json:"id"`
}

type nested struct {
	Base `json:"base"`
	Name string `json:"name"`
}

type zeroable struct {
	Line int `json:"line,omitzero"`
}

type stamped struct {
	At   time.Time `json:"at"`
	Blob []byte    `json:"blob"`
}

type marked struct{}

func (marked) MarshalJSON() ([]byte, error) {
	return []byte(`"x"`), nil
}

type withMark struct {
	Mark marked `json:"mark"`
}

type loop []loop

type plan struct {
	Steps []tree `json:"steps"`
}

type Numbered struct {
	ID int `json:"id"`
}

type shadowing struct {
	Numbered
	Name string `json:"id"`
}

type pointerEmbedded struct {
	*Embedded
	Name string `json:"name"`
}

type base struct {
	ID string `json:"id"`
}

type hiddenBase struct {
	base `json:"base"`
	Name string `json:"name"`
}

type untaggedName struct {
	Name  string
	Other int `json:"Name"`
}

type enumBytes struct {
	Blob []byte `json:"blob" enum:"1"`
}

type withChannel struct {
	Events chan int `json:"events"`
}

type branch struct {
	Name string            `json:"name"`
	Sub  map[string]branch `json:"sub,omitempty"`
}

type SiblingA struct {
	ID int `json:"a_id"`
}

type SiblingB struct {
	ID int `json:"b_id"`
}

type siblings struct {
	SiblingA
	SiblingB
}

type Keyed struct {
	ID int `json:"keyedKey"`
}

type outerKey struct {
	Keyed
	ID string `json:"outer"`
}

type dashName struct {
	Value string `json:"-,"`
}

func panics(f func()) (panicked bool) {
	defer func() {
		panicked = recover() != nil
	}()
	f()
	return false
}

func panicMessage(f func()) (message string) {
	defer func() {
		message = fmt.Sprint(recover())
	}()
	f()
	return ""
}

func TestValidateAcceptsValueThatMatchesForType(t *testing.T) {
	schema := contract.For[verdict]()
	value := []byte(`{"verdict":"changes","findings":[{"path":"a.go","line":3,"problem":"bug"}]}`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil", value, err)
	}
}

func TestValidateNamesPathOfNestedWrongType(t *testing.T) {
	schema := contract.For[verdict]()
	value := []byte(`{"verdict":"changes","findings":[{"path":"a.go","line":"three","problem":"bug"}]}`)
	err := schema.Validate(value)
	if err == nil {
		t.Fatalf("Validate(%s) = nil, want an error naming /findings/0/line", value)
	}
	if !strings.Contains(err.Error(), "/findings/0/line") {
		t.Errorf("Validate error = %q, want it to name /findings/0/line", err)
	}
}

func TestValidateRefusesMissingRequiredField(t *testing.T) {
	schema := contract.For[verdict]()
	value := []byte(`{"verdict":"changes"}`)
	err := schema.Validate(value)
	if err == nil || !strings.Contains(err.Error(), "findings") {
		t.Fatalf("Validate(%s) = %v, want an error naming the missing findings field", value, err)
	}
}

func TestValidateRefusesValueOutsideEnum(t *testing.T) {
	schema := contract.For[verdict]()
	value := []byte(`{"verdict":"maybe","findings":[]}`)
	err := schema.Validate(value)
	if err == nil || !strings.Contains(err.Error(), "/verdict") {
		t.Fatalf("Validate(%s) = %v, want an error naming /verdict", value, err)
	}
}

func TestValidateLeavesOmitemptyFieldOptional(t *testing.T) {
	schema := contract.For[finding]()
	value := []byte(`{"path":"a.go","problem":"bug"}`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil: line is omitempty", value, err)
	}
}

func TestValidateLeavesOmitzeroFieldOptional(t *testing.T) {
	schema := contract.For[zeroable]()
	if err := schema.Validate([]byte(`{}`)); err != nil {
		t.Fatalf("Validate({}) = %v, want nil: line is omitzero", err)
	}
}

func TestValidateRefusesInputThatIsNotJSON(t *testing.T) {
	schema := contract.For[verdict]()
	if err := schema.Validate([]byte(`{"verdict":`)); err == nil {
		t.Fatal("Validate of truncated JSON = nil, want an error")
	}
}

func TestValidateRefusesBadValueWithErrValue(t *testing.T) {
	schema := contract.For[verdict]()
	err := schema.Validate([]byte(`{"verdict":"maybe","findings":[]}`))
	if !errors.Is(err, contract.ErrValue) {
		t.Fatalf("Validate error = %v, want it to wrap ErrValue", err)
	}
}

func TestValidateReportsSchemaThatDoesNotCompileWithErrSchema(t *testing.T) {
	schema, err := contract.Parse([]byte(`{"type":"nonsense"}`))
	if err != nil {
		t.Fatalf("Parse of valid JSON = %v, want nil: compile errors surface at Validate", err)
	}
	err = schema.Validate([]byte(`{}`))
	if !errors.Is(err, contract.ErrSchema) {
		t.Fatalf("Validate error = %v, want it to wrap ErrSchema", err)
	}
}

func TestParseRefusesSchemaThatIsNotJSON(t *testing.T) {
	if _, err := contract.Parse([]byte(`{"type":`)); err == nil {
		t.Fatal("Parse of truncated JSON = nil, want an error")
	}
}

func TestValidateChecksValueAgainstParsedSchema(t *testing.T) {
	schema, err := contract.Parse([]byte(`{"type":"object","required":["a"]}`))
	if err != nil {
		t.Fatalf("Parse = %v, want nil", err)
	}
	if err := schema.Validate([]byte(`{"a":1}`)); err != nil {
		t.Fatalf("Validate({\"a\":1}) = %v, want nil", err)
	}
}

func TestValidateNamesMissingFieldOfParsedSchema(t *testing.T) {
	schema, err := contract.Parse([]byte(`{"type":"object","required":["missingField"]}`))
	if err != nil {
		t.Fatalf("Parse = %v, want nil", err)
	}
	err = schema.Validate([]byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "missingField") {
		t.Fatalf("Validate({}) = %v, want an error naming the missing field missingField", err)
	}
}

func TestValidateKeepsValidationErrorForErrorsAs(t *testing.T) {
	schema := contract.For[verdict]()
	err := schema.Validate([]byte(`{"verdict":"maybe","findings":[]}`))
	var invalid *jsonschema.ValidationError
	if !errors.As(err, &invalid) {
		t.Fatalf("Validate error = %v, want errors.As to reach a *jsonschema.ValidationError", err)
	}
}

func TestForRecursiveStructInsideSliceValidatesNestedValue(t *testing.T) {
	schema := contract.For[plan]()
	value := []byte(`{"steps":[{"name":"root","children":[{"name":"a"}]}]}`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil", value, err)
	}
}

func TestForSliceOfRecursiveStructValidatesNestedValue(t *testing.T) {
	schema := contract.For[[]tree]()
	value := []byte(`[{"name":"a","children":[{"name":"b"}]}]`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil", value, err)
	}
}

func TestValidateAcceptsShallowFieldThatShadowsEmbeddedJSONName(t *testing.T) {
	schema := contract.For[shadowing]()
	if err := schema.Validate([]byte(`{"id":"x"}`)); err != nil {
		t.Fatalf("Validate of shadowing string id = %v, want nil: the outer ID wins over the embedded one", err)
	}
}

func TestValidateRefusesNumberForShadowedEmbeddedJSONName(t *testing.T) {
	schema := contract.For[shadowing]()
	err := schema.Validate([]byte(`{"id":3}`))
	if err == nil || !strings.Contains(err.Error(), "/id") {
		t.Fatalf("Validate of numeric id = %v, want an error naming /id: the embedded int ID is shadowed", err)
	}
}

func TestValidateRequiresFieldOfEachSiblingEmbeddedStruct(t *testing.T) {
	schema := contract.For[siblings]()
	err := schema.Validate([]byte(`{"a_id":1}`))
	if err == nil || !strings.Contains(err.Error(), "b_id") {
		t.Fatalf("Validate without b_id = %v, want an error naming b_id: encoding/json emits both sibling fields", err)
	}
}

func TestValidateAcceptsBothSiblingEmbeddedFields(t *testing.T) {
	schema := contract.For[siblings]()
	if err := schema.Validate([]byte(`{"a_id":1,"b_id":2}`)); err != nil {
		t.Fatalf("Validate of a_id and b_id = %v, want nil", err)
	}
}

func TestValidateRefusesNumberForEmbeddedFieldWhoseGoNameIsShadowed(t *testing.T) {
	schema := contract.For[outerKey]()
	err := schema.Validate([]byte(`{"outer":"x","keyedKey":"s"}`))
	if err == nil || !strings.Contains(err.Error(), "/keyedKey") {
		t.Fatalf("Validate of string keyedKey = %v, want an error naming /keyedKey: the embedded int ID is emitted under keyedKey", err)
	}
}

func TestValidateRequiresEmbeddedFieldWhoseGoNameIsShadowed(t *testing.T) {
	schema := contract.For[outerKey]()
	err := schema.Validate([]byte(`{"outer":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "keyedKey") {
		t.Fatalf("Validate without keyedKey = %v, want an error naming keyedKey", err)
	}
}

func TestValidateAcceptsFieldNamedDashWithDashTag(t *testing.T) {
	schema := contract.For[dashName]()
	if err := schema.Validate([]byte(`{"-":"v"}`)); err != nil {
		t.Fatalf("Validate of field named - = %v, want nil: json:\"-,\" names the field -", err)
	}
}

func TestValidateRefusesNumberForFieldNamedDash(t *testing.T) {
	schema := contract.For[dashName]()
	err := schema.Validate([]byte(`{"-":3}`))
	if err == nil || !strings.Contains(err.Error(), "/-") {
		t.Fatalf("Validate of numeric - = %v, want an error naming /-", err)
	}
}

func TestValidateReportsEachProblemPathOnce(t *testing.T) {
	schema := contract.For[verdict]()
	err := schema.Validate([]byte(`{"verdict":"changes","findings":[{"path":"a.go","line":"three","problem":"bug"}]}`))
	if n := strings.Count(err.Error(), "/findings/0/line"); n != 1 {
		t.Fatalf("Validate error %q names /findings/0/line %d times, want 1", err, n)
	}
}

func TestForRecursiveStructInsideMapValidatesNestedValue(t *testing.T) {
	schema := contract.For[branch]()
	value := []byte(`{"name":"root","sub":{"a":{"name":"b","sub":{"c":{"name":"d"}}}}}`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil", value, err)
	}
}

func TestValidateNamesPathThroughMapOfRecursiveStruct(t *testing.T) {
	schema := contract.For[branch]()
	value := []byte(`{"name":"root","sub":{"a":{"name":"b","sub":{"c":{"x":1}}}}}`)
	err := schema.Validate(value)
	if err == nil || !strings.Contains(err.Error(), "/sub/a/sub/c") {
		t.Fatalf("Validate(%s) = %v, want an error naming /sub/a/sub/c", value, err)
	}
}

func TestValidateRefusesUntaggedFieldThatSharesNameWithTaggedField(t *testing.T) {
	schema := contract.For[untaggedName]()
	err := schema.Validate([]byte(`{"Name":"n"}`))
	if err == nil || !strings.Contains(err.Error(), "/Name") {
		t.Fatalf("Validate of string Name = %v, want an error naming /Name: the tagged int Other owns the name, encoding/json drops untagged Name", err)
	}
}

func TestValidateAllowsOmittedFieldPromotedThroughNilPointer(t *testing.T) {
	schema := contract.For[pointerEmbedded]()
	if err := schema.Validate([]byte(`{"name":"n"}`)); err != nil {
		t.Fatalf("Validate without promoted id = %v, want nil: encoding/json omits id when the pointer is nil", err)
	}
}

func TestValidateRequiresTaggedUnexportedEmbeddedStruct(t *testing.T) {
	schema := contract.For[hiddenBase]()
	err := schema.Validate([]byte(`{"name":"n"}`))
	if err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("Validate without base = %v, want an error naming base: encoding/json emits the tagged embed", err)
	}
}

func TestForPanicsWithContractMessageOnEnumOfBytes(t *testing.T) {
	message := panicMessage(func() { contract.For[enumBytes]() })
	if !strings.Contains(message, "contract:") {
		t.Fatalf("For of enum on []byte panicked with %q, want a contract: message naming the type", message)
	}
}

func TestRawKeepsFieldDescription(t *testing.T) {
	raw := string(contract.For[finding]().Raw())
	if !strings.Contains(raw, `"description":"file the finding is in"`) {
		t.Fatalf("Raw() = %s, want the desc tag of Path as its description", raw)
	}
}

func TestForRecursiveStructValidatesNestedValue(t *testing.T) {
	schema := contract.For[tree]()
	value := []byte(`{"name":"root","children":[{"name":"a","children":[{"name":"b"}]}]}`)
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%s) = %v, want nil", value, err)
	}
}

func TestValidateNamesPathOfNestedWrongValueInRecursiveStruct(t *testing.T) {
	schema := contract.For[tree]()
	value := []byte(`{"name":"root","children":[{"name":"a","children":[{"age":1}]}]}`)
	err := schema.Validate(value)
	if err == nil || !strings.Contains(err.Error(), "/children/0/children/0") {
		t.Fatalf("Validate(%s) = %v, want an error naming /children/0/children/0", value, err)
	}
}

func TestValidateAcceptsEnumOnSliceItems(t *testing.T) {
	schema := contract.For[tagged]()
	if err := schema.Validate([]byte(`{"tags":["a","b"]}`)); err != nil {
		t.Fatalf("Validate of tags within enum = %v, want nil", err)
	}
}

func TestValidateRefusesSliceItemOutsideEnum(t *testing.T) {
	schema := contract.For[tagged]()
	err := schema.Validate([]byte(`{"tags":["c"]}`))
	if err == nil || !strings.Contains(err.Error(), "/tags/0") {
		t.Fatalf("Validate of tag c = %v, want an error naming /tags/0", err)
	}
}

func TestValidateAcceptsNumberInIntegerEnum(t *testing.T) {
	schema := contract.For[leveled]()
	if err := schema.Validate([]byte(`{"level":2}`)); err != nil {
		t.Fatalf("Validate of level 2 = %v, want nil", err)
	}
}

func TestValidateRefusesNumberOutsideIntegerEnum(t *testing.T) {
	schema := contract.For[leveled]()
	err := schema.Validate([]byte(`{"level":3}`))
	if err == nil || !strings.Contains(err.Error(), "/level") {
		t.Fatalf("Validate of level 3 = %v, want an error naming /level", err)
	}
}

func TestForPanicsOnChannelField(t *testing.T) {
	if !panics(func() { contract.For[withChannel]() }) {
		t.Fatal("For of a struct with a chan field did not panic, want a panic naming the type")
	}
}

func TestForPanicsOnSliceThatContainsItself(t *testing.T) {
	if !panics(func() { contract.For[loop]() }) {
		t.Fatal("For of a self-containing slice did not panic, want a panic instead of unbounded recursion")
	}
}

func TestForAnyValidatesAnyJSON(t *testing.T) {
	if err := contract.For[any]().Validate([]byte(`{"a":[1]}`)); err != nil {
		t.Fatalf("Validate with For[any] = %v, want nil", err)
	}
}

func TestValidateAcceptsRFC3339StringForTime(t *testing.T) {
	schema := contract.For[stamped]()
	if err := schema.Validate([]byte(`{"at":"2024-01-02T03:04:05Z","blob":"aGk="}`)); err != nil {
		t.Fatalf("Validate of RFC 3339 time and base64 bytes = %v, want nil", err)
	}
}

func TestValidateRefusesNumberForTime(t *testing.T) {
	schema := contract.For[stamped]()
	err := schema.Validate([]byte(`{"at":3,"blob":"aGk="}`))
	if err == nil || !strings.Contains(err.Error(), "/at") {
		t.Fatalf("Validate of numeric time = %v, want an error naming /at", err)
	}
}

func TestValidateAcceptsValueFromCustomMarshaler(t *testing.T) {
	schema := contract.For[withMark]()
	if err := schema.Validate([]byte(`{"mark":"x"}`)); err != nil {
		t.Fatalf("Validate of custom marshaler value = %v, want nil", err)
	}
}

func TestValidateAcceptsEmbeddedStructFieldsAtTopLevel(t *testing.T) {
	schema := contract.For[embedded]()
	if err := schema.Validate([]byte(`{"embeddedKey":"x","name":"n"}`)); err != nil {
		t.Fatalf("Validate of promoted field embeddedKey = %v, want nil", err)
	}
}

func TestValidateRefusesMissingPromotedFieldOfEmbeddedStruct(t *testing.T) {
	schema := contract.For[embedded]()
	err := schema.Validate([]byte(`{"name":"n"}`))
	if err == nil || !strings.Contains(err.Error(), "embeddedKey") {
		t.Fatalf("Validate without embeddedKey = %v, want an error naming embeddedKey", err)
	}
}

func TestValidateAcceptsTaggedEmbeddedStructAsNestedObject(t *testing.T) {
	schema := contract.For[nested]()
	if err := schema.Validate([]byte(`{"base":{"id":"x"},"name":"n"}`)); err != nil {
		t.Fatalf("Validate of nested base object = %v, want nil", err)
	}
}

func TestValidateRefusesTaggedEmbeddedStructFlattened(t *testing.T) {
	schema := contract.For[nested]()
	err := schema.Validate([]byte(`{"id":"x","name":"n"}`))
	if err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("Validate with flattened id = %v, want an error naming base", err)
	}
}

func BenchmarkValidate(b *testing.B) {
	schema := contract.For[verdict]()
	value := []byte(`{"verdict":"changes","findings":[{"path":"a.go","line":3,"problem":"bug"},{"path":"b.go","line":9,"problem":"race"}]}`)
	b.ReportAllocs()
	for b.Loop() {
		if err := schema.Validate(value); err != nil {
			b.Fatal(err)
		}
	}
}

func TestReferencesStayInsideTheSchema(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("other.json", []byte("true"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"#/$defs/foo", "other.json"} {
		s, err := contract.Parse([]byte(fmt.Sprintf(`{"$defs":{"foo":{"type":"string"}},"$ref":%q}`, ref)))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Compile(); (err == nil) != (ref == "#/$defs/foo") {
			t.Errorf("reference %q: %v", ref, err)
		}
	}
}
