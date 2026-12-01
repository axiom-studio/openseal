package capability

// AppAccount is what a person enters to connect a key app: one saved
// account whose fields each fill one credential kind of the Skill.
type AppAccount struct {
	Fields []AppAccountField `json:"fields"`
}

// AppAccountField is one field of a key app's account. Name is the field
// of the saved account and Kind the credential kind its value fills.
type AppAccountField struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Hint        string `json:"hint,omitempty"`
}
