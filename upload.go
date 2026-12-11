package goichi

import "github.com/goichi-dev/goichi/core"

// Errors returned by Context.SaveUpload, re-exported from the core package.
var (
	ErrUploadTooLarge = core.ErrUploadTooLarge
	ErrUploadType     = core.ErrUploadType
)

// UploadRules limits what Context.SaveUpload accepts; see core.UploadRules.
type UploadRules = core.UploadRules
