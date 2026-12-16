package ai

// GenericSupport describes reviewed format support. It never grants a read.
type GenericSupport struct {
	Name                                                           string
	Selectable                                                     bool
	Session, Instruction, NativeRequest, Model, Counters, Duration bool
	Origin                                                         string
}
type registration struct {
	parser  Parser
	support GenericSupport
}

var reviewed = []registration{
	{Kimi{}, GenericSupport{Name: "kimi", Selectable: true, Session: true, Instruction: true, Counters: true, Duration: true, Origin: "shell-history"}},
	{KiloCode{}, GenericSupport{Name: "kilocode", Selectable: true, Session: true, Instruction: true, Counters: true, Origin: "resume-feedback"}},
	{Crush{}, GenericSupport{Name: "crush", Selectable: true, Session: true, Instruction: true, NativeRequest: true, Model: true, Origin: "probable-only"}},
	{Droid{}, GenericSupport{Name: "droid", Session: true, Instruction: true, Model: true, Counters: true}},
	{ClineCLI{}, GenericSupport{Name: "cline-cli", Session: true, Instruction: true, NativeRequest: true, Model: true, Counters: true}},
	{CursorAgent{}, GenericSupport{Name: "cursor-agent", Session: true, Instruction: true, Model: true}},
	{Forge{}, GenericSupport{Name: "forge", Session: true, Instruction: true, Model: true, Counters: true}},
	{MistralVibe{}, GenericSupport{Name: "mistral-vibe", Session: true, Instruction: true, Model: true, Counters: true}},
	{Codebuff{}, GenericSupport{Name: "codebuff", Session: true, Instruction: true, NativeRequest: true}},
	{OMP{}, GenericSupport{Name: "omp", Session: true, Instruction: true, NativeRequest: true, Model: true, Counters: true}},
}

func GenericProviders() []GenericSupport {
	var result []GenericSupport
	for _, r := range reviewed {
		result = append(result, r.support)
	}
	return result
}

func selectedProfile(name string) (genericProfile, error) {
	for _, r := range reviewed {
		if r.support.Name == name && r.support.Selectable {
			for _, p := range genericProfiles {
				if p.Parser.Name() == r.parser.Name() {
					return p, nil
				}
			}
		}
	}
	return genericProfile{}, errGenericObservation
}
