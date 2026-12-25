package httpx

import (
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

// validate is created once and is safe for concurrent use by multiple
// goroutines; its configuration is never mutated after initialization.
var validate = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name := strings.SplitN(fld.Tag.Get("json"), ",", 2)[0]
		if name == "" || name == "-" {
			return fld.Name
		}
		return name
	})
	return v
}

// Validate checks struct tags and returns a VALIDATION_FAILED application
// error with per-field messages. Unknown fields are decoded earlier by
// DecodeJSON.
func Validate(v any) error {
	err := validate.Struct(v)
	if err == nil {
		return nil
	}
	var verrs validator.ValidationErrors
	if !asValidationErrors(err, &verrs) {
		return apperr.Internal(err)
	}
	fields := make(map[string]string, len(verrs))
	for _, fe := range verrs {
		field := fe.Field()
		switch fe.Tag() {
		case "required":
			fields[field] = "is required"
		case "email":
			fields[field] = "must be a valid email address"
		case "min":
			fields[field] = "must be at least " + fe.Param() + " characters"
		case "max":
			fields[field] = "must be at most " + fe.Param() + " characters"
		case "oneof":
			fields[field] = "must be one of: " + fe.Param()
		case "gte":
			fields[field] = "must be at least " + fe.Param()
		case "lte":
			fields[field] = "must be at most " + fe.Param()
		case "url":
			fields[field] = "must be a valid URL"
		default:
			fields[field] = "is invalid"
		}
	}
	return apperr.Validation(fields)
}

func asValidationErrors(err error, target *validator.ValidationErrors) bool {
	verrs, ok := err.(validator.ValidationErrors)
	if ok {
		*target = verrs
	}
	return ok
}
