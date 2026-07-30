package store

type GetOptions struct {
	SkillsDir string
	LogFile   string
}

type GetResult struct {
	Name        string
	Kind        string
	Scope       string
	Inject      string
	Tags        []string
	Description string
	Body        string
	Path        string
	PlacedPath  string
}

type getLogRecord struct {
	Tool   string       `json:"tool"`
	Input  getLogInput  `json:"input"`
	Result getLogResult `json:"result"`
}

type getLogInput struct {
	Name string `json:"name"`
}

type getLogResult struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Placed     bool   `json:"placed"`
	PlacedPath string `json:"placedPath,omitempty"`
}

func getEntry(storePath, name string, options GetOptions) (GetResult, error) {
	entry, err := readEntry(storePath, name)
	if err != nil {
		return GetResult{}, err
	}
	placedPath := ""
	if entry.Kind == "skill" && options.SkillsDir != "" {
		placedPath, err = placeSkill(entry, options.SkillsDir)
		if err != nil {
			return GetResult{}, err
		}
	}
	result := GetResult{
		Name:        entry.Name,
		Kind:        entry.Kind,
		Scope:       entry.Scope,
		Inject:      entry.Inject,
		Tags:        entry.Tags,
		Description: entry.Description,
		Body:        entry.Body,
		Path:        entry.Path,
		PlacedPath:  placedPath,
	}
	err = appendLog(options.LogFile, getLogRecord{
		Tool:  "get_entry",
		Input: getLogInput{Name: name},
		Result: getLogResult{
			Name:       entry.Name,
			Kind:       entry.Kind,
			Path:       entry.Path,
			Placed:     placedPath != "",
			PlacedPath: placedPath,
		},
	})
	if err != nil {
		return GetResult{}, err
	}
	return result, nil
}
