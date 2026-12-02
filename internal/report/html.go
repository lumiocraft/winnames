package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

//go:embed report.html.tmpl
var htmlTemplate string

// dataPlaceholder in the embedded template is replaced with the
// marshalled document. encoding/json escapes <, > and & in strings,
// so the JSON is safe inside a <script> block as-is.
const dataPlaceholder = "__RUN_DATA_JSON__"

// HTMLWriter renders the self-contained report page. The whole RunDoc
// travels inside the page as JSON; the page renders every section
// client-side, so the file works opened from disk with no assets.
type HTMLWriter struct{}

func (HTMLWriter) Name() string { return "html" }
func (HTMLWriter) Ext() string  { return "html" }

func (HTMLWriter) Write(w io.Writer, doc *RunDoc) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("report: marshal run document: %w", err)
	}
	// Belt and braces on top of encoding/json's own escaping: a closing
	// script tag in any string must never reach the page.
	if strings.Contains(string(data), "</") {
		data = []byte(strings.ReplaceAll(string(data), "</", `<\/`))
	}
	page := strings.Replace(htmlTemplate, dataPlaceholder, string(data), 1)
	if page == htmlTemplate {
		return fmt.Errorf("report: embedded template is missing the data placeholder")
	}
	_, err = io.WriteString(w, page)
	return err
}
