package api

import "errors"

var ErrCaptivePortal = errors.New("the network returned a captive portal or sign-in page instead of the API")
