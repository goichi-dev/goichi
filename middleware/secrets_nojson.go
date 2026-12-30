//go:build !goexperiment.jsonv2

package middleware

// json keeps nothing: GOEXPERIMENT=nojsonv2, which makes a Worker smaller, leaves
// out the package that reads the names.
func (s secretNames) json([]byte, int) keptText { return keptText{cut: true} }
