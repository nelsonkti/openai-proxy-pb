package server

import _ "embed"

//go:embed adminui/billing_helpers.js
var billingHelpersScript string

//go:embed adminui/ledger.html
var adminLedgerSection string

//go:embed adminui/ledger.js
var adminLedgerScript string

//go:embed adminui/logs.css
var logsCSS string

//go:embed adminui/errors.js
var errorsScript string
