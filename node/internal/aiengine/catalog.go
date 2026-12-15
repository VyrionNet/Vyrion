package aiengine

import "strings"

import "runtime"

// LlamaTag is the pinned llama.cpp release the node installs.
const LlamaTag = "b11800"

// Runtime is one prebuilt llama.cpp download for a platform.
type Runtime struct {
	Variant string // cpu | vulkan | cuda | metal
	Label   string
	URL     string
	SHA256  string
	Extra   []Asset // additional archives extracted into the same folder (CUDA runtime)
}

type Asset struct {
	URL    string
	SHA256 string
}

const relBase = "https://github.com/ggml-org/llama.cpp/releases/download/" + LlamaTag + "/"

// Checksums were computed from the official release assets of LlamaTag.
var runtimes = map[string][]Runtime{
	"windows/amd64": {
		{Variant: "vulkan", Label: "GPU or CPU (Vulkan; NVIDIA, AMD and Intel GPUs, falls back to CPU)",
			URL: relBase + "llama-" + LlamaTag + "-bin-win-vulkan-x64.zip", SHA256: "71b56d08a428ad7fbf1643a7a505e643d90bca7dc77138ebfae22adf0e845a01"},
		{Variant: "cpu", Label: "CPU only",
			URL: relBase + "llama-" + LlamaTag + "-bin-win-cpu-x64.zip", SHA256: "99154bbdcec5a62b8d45884b016830699e29cf1464536edcc542a69b42349e7d"},
		{Variant: "cuda", Label: "NVIDIA CUDA 12 (fastest on NVIDIA; ~660 MB download)",
			URL: relBase + "llama-" + LlamaTag + "-bin-win-cuda-12.4-x64.zip", SHA256: "80e7cb24b95332415ad3765ddc9b6555afbce96e4f47514cb29d86158b8f53fc",
			Extra: []Asset{{URL: relBase + "cudart-llama-bin-win-cuda-12.4-x64.zip", SHA256: "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6"}}},
	},
	"linux/amd64": {
		{Variant: "cpu", Label: "CPU",
			URL: relBase + "llama-" + LlamaTag + "-bin-ubuntu-x64.tar.gz", SHA256: "81b133a0cd266851ebbe3eea21edf87e045d381699026a620cf1387f0cf55fe3"},
		{Variant: "vulkan", Label: "GPU (Vulkan)",
			URL: relBase + "llama-" + LlamaTag + "-bin-ubuntu-vulkan-x64.tar.gz", SHA256: "ba5ffa8b23ad2c130ee60d6f384170f191b059aa67ec12f1482a07b01f146902"},
	},
	"darwin/arm64": {
		{Variant: "metal", Label: "Apple Silicon (Metal GPU)",
			URL: relBase + "llama-" + LlamaTag + "-bin-macos-arm64.tar.gz", SHA256: "6dd79d687754c2e6dd93fe3b921d26b05cff23e23283b7bcd6cbb79ba52e0d79"},
	},
	"darwin/amd64": {
		{Variant: "cpu", Label: "Intel Mac (CPU)",
			URL: relBase + "llama-" + LlamaTag + "-bin-macos-x64.tar.gz", SHA256: "2e7017c5ade164607e680aa98bd50afb9a4ccb231a2729ba3b7ccbc400fea14e"},
	},
}

// Runtimes available for this computer; the first is the default.
func Runtimes() []Runtime { return runtimes[runtime.GOOS+"/"+runtime.GOARCH] }

// Model is a downloadable open-weights chat model (GGUF).
type Model struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
	SizeMB  int    `json:"size_mb"`
	RAMGB   int    `json:"ram_gb"`
	License string `json:"license"`
	URL     string `json:"url"`
	File    string `json:"file"`
	Family  string `json:"family"`
	Default bool   `json:"default,omitempty"`
}

// Models: integrity is checked against the SHA-256 that Hugging Face
// publishes for each file (X-Linked-Etag) at download time.
var Models = []Model{
	{ID: "qwen2.5-1.5b", Name: "Qwen2.5 1.5B Instruct (fast)", SizeMB: 1120, RAMGB: 4, License: "Apache-2.0", Family: "qwen",
		Summary: "Small and quick. Runs on almost any PC; good for short chats.",
		URL:     "https://huggingface.co/Qwen/Qwen2.5-1.5B-Instruct-GGUF/resolve/main/qwen2.5-1.5b-instruct-q4_k_m.gguf",
		File:    "qwen2.5-1.5b-instruct-q4_k_m.gguf"},
	{ID: "llama3.2-3b", Name: "Llama 3.2 3B Instruct (recommended)", SizeMB: 2020, RAMGB: 8, License: "Llama 3.2 Community License", Family: "llama",
		Summary: "Best balance of quality and speed on a normal PC.", Default: true,
		URL:  "https://huggingface.co/bartowski/Llama-3.2-3B-Instruct-GGUF/resolve/main/Llama-3.2-3B-Instruct-Q4_K_M.gguf",
		File: "Llama-3.2-3B-Instruct-Q4_K_M.gguf"},
	{ID: "phi4-mini", Name: "Phi-4 mini Instruct (Microsoft)", SizeMB: 2490, RAMGB: 8, License: "MIT", Family: "phi",
		Summary: "Small model that is strong at reasoning and maths for its size.",
		URL:     "https://huggingface.co/bartowski/microsoft_Phi-4-mini-instruct-GGUF/resolve/main/microsoft_Phi-4-mini-instruct-Q4_K_M.gguf",
		File:    "microsoft_Phi-4-mini-instruct-Q4_K_M.gguf"},
	{ID: "llama3.1-8b", Name: "Llama 3.1 8B Instruct (smart)", SizeMB: 4920, RAMGB: 16, License: "Llama 3.1 Community License", Family: "llama",
		Summary: "Noticeably smarter answers. Best with a GPU or 16 GB+ RAM.",
		URL:     "https://huggingface.co/bartowski/Meta-Llama-3.1-8B-Instruct-GGUF/resolve/main/Meta-Llama-3.1-8B-Instruct-Q4_K_M.gguf",
		File:    "Meta-Llama-3.1-8B-Instruct-Q4_K_M.gguf"},
	{ID: "qwen2.5-7b", Name: "Qwen2.5 7B Instruct (Alibaba)", SizeMB: 4680, RAMGB: 16, License: "Apache-2.0", Family: "qwen",
		Summary: "Strong all-rounder, good at code, maths and many languages.",
		URL:     "https://huggingface.co/lmstudio-community/Qwen2.5-7B-Instruct-GGUF/resolve/main/Qwen2.5-7B-Instruct-Q4_K_M.gguf",
		File:    "Qwen2.5-7B-Instruct-Q4_K_M.gguf"},
	{ID: "mistral-7b", Name: "Mistral 7B Instruct v0.3 (Mistral AI)", SizeMB: 4370, RAMGB: 16, License: "Apache-2.0", Family: "mistral",
		Summary: "European model with its own training data; concise and fast.",
		URL:     "https://huggingface.co/bartowski/Mistral-7B-Instruct-v0.3-GGUF/resolve/main/Mistral-7B-Instruct-v0.3-Q4_K_M.gguf",
		File:    "Mistral-7B-Instruct-v0.3-Q4_K_M.gguf"},
	{ID: "gemma2-9b", Name: "Gemma 2 9B Instruct (Google)", SizeMB: 5760, RAMGB: 16, License: "Gemma Terms of Use", Family: "gemma",
		Summary: "Google's open model: thoughtful, well-written answers. Larger download.",
		URL:     "https://huggingface.co/bartowski/gemma-2-9b-it-GGUF/resolve/main/gemma-2-9b-it-Q4_K_M.gguf",
		File:    "gemma-2-9b-it-Q4_K_M.gguf"},
}

// Families: model families as people know them.
var Families = []string{"llama", "qwen", "gemma", "mistral", "phi", "deepseek"}

// Family guesses a model's family from its name or file name ("" if unknown).
func Family(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "deepseek"):
		return "deepseek"
	case strings.Contains(n, "qwen") || strings.Contains(n, "qwq"):
		return "qwen"
	case strings.Contains(n, "llama"):
		return "llama"
	case strings.Contains(n, "gemma"):
		return "gemma"
	case strings.Contains(n, "mistral") || strings.Contains(n, "mixtral") || strings.Contains(n, "ministral") || strings.Contains(n, "nemo"):
		return "mistral"
	case strings.Contains(n, "phi"):
		return "phi"
	}
	return ""
}

func modelByID(id string) (Model, bool) {
	for _, m := range Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}
