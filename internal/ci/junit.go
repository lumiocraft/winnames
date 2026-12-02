package ci

import (
	"encoding/xml"
	"fmt"
	"io"
)

type jCase struct {
	XMLName   xml.Name `xml:"testcase"`
	Name      string   `xml:"name,attr"`
	Classname string   `xml:"classname,attr"`
	Time      string   `xml:"time,attr"`
	Failure   *jFail   `xml:"failure,omitempty"`
}
type jFail struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Body    string `xml:",chardata"`
}
type jSuite struct {
	XMLName  xml.Name `xml:"testsuite"`
	Name     string   `xml:"name,attr"`
	Tests    int      `xml:"tests,attr"`
	Failures int      `xml:"failures,attr"`
	Time     string   `xml:"time,attr"`
	Cases    []jCase  `xml:"testcase"`
}

// WriteJUnit writes one testcase per threshold (and per regression finding)
// so CI systems show each rule as a test result.
func WriteJUnit(w io.Writer, s *Summary, res []Result, reg []Finding) error {
	suite := jSuite{Name: "classload " + s.Name, Time: fmt.Sprintf("%.3f", s.Duration)}
	for _, r := range res {
		c := jCase{Name: r.Metric + " " + r.Expr, Classname: "classload.thresholds", Time: "0"}
		if !r.Pass {
			msg := fmt.Sprintf("%s %s: actual %s", r.Metric, r.Expr, trim(r.Actual))
			if r.Error != "" {
				msg = r.Error
			}
			c.Failure = &jFail{Message: msg, Type: "ThresholdFailed", Body: msg}
		}
		suite.Cases = append(suite.Cases, c)
	}
	for _, f := range reg {
		c := jCase{Name: f.Metric + " " + f.Stat + " vs baseline", Classname: "classload.regression", Time: "0"}
		if f.Regressed {
			c.Failure = &jFail{Message: f.String(), Type: "Regression", Body: f.String()}
		}
		suite.Cases = append(suite.Cases, c)
	}
	suite.Tests = len(suite.Cases)
	for _, c := range suite.Cases {
		if c.Failure != nil {
			suite.Failures++
		}
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(suite); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}
