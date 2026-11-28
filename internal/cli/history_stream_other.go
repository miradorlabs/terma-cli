//go:build !unix

package cli

func ignoreStreamSIGPIPE() func() { return func() {} }
