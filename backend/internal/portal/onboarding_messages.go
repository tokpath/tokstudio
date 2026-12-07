package portal

import "strings"

type onboardingNotice struct {
	Template string            `json:"template"`
	Params   map[string]string `json:"params,omitempty"`
}

func (m onboardingNotice) text() string {
	replacements := make([]string, 0, 2*len(m.Params))
	for key, value := range m.Params {
		replacements = append(replacements, "{"+key+"}", value)
	}
	return strings.NewReplacer(replacements...).Replace(m.Template)
}

func (r *onboardingRowReview) issue(template string, params ...string) {
	msg := onboardingMessage(template, params...)
	r.IssueDetails = append(r.IssueDetails, msg)
	r.Issues = append(r.Issues, msg.text())
}

func (r *onboardingRowReview) difference(template string, params ...string) {
	msg := onboardingMessage(template, params...)
	r.DifferenceDetails = append(r.DifferenceDetails, msg)
	r.Differences = append(r.Differences, msg.text())
}

func onboardingMessage(template string, params ...string) onboardingNotice {
	message := onboardingNotice{Template: template}
	if len(params) > 0 {
		message.Params = make(map[string]string, len(params)/2)
		for i := 0; i+1 < len(params); i += 2 {
			message.Params[params[i]] = params[i+1]
		}
	}
	return message
}

func (r *onboardingPublishRow) setIssue(template string) {
	message := onboardingMessage(template)
	r.IssueDetails, r.Issues = []onboardingNotice{message}, []string{message.text()}
}

func (r *onboardingPreviewResult) setFXIssue(code, template string) {
	message := onboardingMessage(template)
	r.FXIssueCode, r.FXIssueDetail, r.FXIssue = code, &message, message.text()
}
