package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	ErrSchema = errors.New("contract: schema does not compile")
	ErrValue  = errors.New("contract: value does not match the schema")
)

type Schema struct {
	compiled *compiled
}

type compiled struct {
	raw    []byte
	once   sync.Once
	schema *jsonschema.Schema
	err    error
}

func Parse(raw []byte) (Schema, error) {
	if !json.Valid(raw) {
		return Schema{}, errors.New("contract: schema is not valid JSON")
	}
	return Schema{compiled: &compiled{raw: raw}}, nil
}

func (s Schema) IsZero() bool {
	return s.compiled == nil
}

func (s Schema) Raw() []byte {
	return s.compiled.raw
}

func (s Schema) Compile() error {
	if _, err := s.compiled.load(); err != nil {
		return fmt.Errorf("%w: %w", ErrSchema, err)
	}
	return nil
}

func (s Schema) Validate(raw []byte) error {
	if err := s.Compile(); err != nil {
		return err
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%w: value is not valid JSON: %w", ErrValue, err)
	}
	return describe(s.compiled.schema.Validate(instance))
}

func (c *compiled) load() (*jsonschema.Schema, error) {
	c.once.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.raw))
		if err != nil {
			c.err = err
			return
		}
		compiler := jsonschema.NewCompiler()
		compiler.UseLoader(nil)
		if err := compiler.AddResource(schemaURL, doc); err != nil {
			c.err = err
			return
		}
		c.schema, c.err = compiler.Compile(schemaURL)
	})
	return c.schema, c.err
}

const schemaURL = "contract.json"

func describe(err error) error {
	if err == nil {
		return nil
	}
	var invalid *jsonschema.ValidationError
	if !errors.As(err, &invalid) {
		return fmt.Errorf("%w: %w", ErrValue, err)
	}
	return violation{problems: leafErrors(invalid, nil), cause: invalid}
}

type violation struct {
	problems []string
	cause    *jsonschema.ValidationError
}

func (v violation) Error() string {
	return fmt.Sprintf("%v: %s", ErrValue, strings.Join(v.problems, "; "))
}

func (v violation) Unwrap() []error {
	return []error{ErrValue, v.cause}
}

func leafErrors(invalid *jsonschema.ValidationError, problems []string) []string {
	if len(invalid.Causes) == 0 {
		return append(problems, invalid.Error())
	}
	for _, cause := range invalid.Causes {
		problems = leafErrors(cause, problems)
	}
	return problems
}
