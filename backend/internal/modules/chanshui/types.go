package chanshui

const MemoryCeiling uint64 = 500000000
const sliceName = "transithub-chanshui.slice"

type Owner struct {
	UserID      string `json:"userId"`
	WorkspaceID string `json:"workspaceId"`
}

type Credential struct {
	BaseURL       string
	Key           string
	Protocol      string
	AnthropicAuth string
}

type Problem struct {
	Message         string `json:"message"`
	Step            string `json:"step"`
	OperationResult string `json:"operationResult"`
	Detail          string `json:"detail,omitempty"`
	Retryable       bool   `json:"retryable"`
	Status          int    `json:"-"`
}

func (e *Problem) Error() string { return e.Message }

func problem(status int, step, message string) *Problem {
	return &Problem{Status: status, Step: step, Message: message, OperationResult: "not_started", Retryable: true}
}

func asProblem(err error) *Problem {
	if p, ok := err.(*Problem); ok {
		return p
	}
	return problem(503, "runtime", "模型检测处理未完成，未收到可显示的原因。请查看检测服务日志再核查结果")
}
