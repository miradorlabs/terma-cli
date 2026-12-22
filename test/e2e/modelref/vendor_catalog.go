package main

var (
	mistral = &vendor{
		id: "mistral", name: "Mistral",
		docsURL:      "https://docs.mistral.ai/getting-started/models/",
		changelogURL: "https://docs.mistral.ai/getting-started/changelog/",
		modelsdev:    "mistral",
		openrouter:   []string{"mistralai"},
		catalogLists: true,
		ownPrefixes:  []string{"mistral", "ministral", "magistral", "codestral", "devstral", "pixtral", "voxtral", "mixtral", "mathstral", "open-mistral", "open-mixtral"},
	}
	moonshot = &vendor{
		id: "moonshot", name: "Moonshot AI",
		docsURL:      "https://platform.moonshot.ai/docs/overview",
		modelsdev:    "moonshotai",
		openrouter:   []string{"moonshotai"},
		catalogLists: true,
		ownPrefixes:  []string{"kimi", "moonshot"},
	}
	deepseek = &vendor{
		id: "deepseek", name: "DeepSeek",
		docsURL:      "https://api-docs.deepseek.com/quick_start/pricing",
		modelsdev:    "deepseek",
		openrouter:   []string{"deepseek"},
		catalogLists: true,
		ownPrefixes:  []string{"deepseek"},
	}
	alibaba = &vendor{
		id: "alibaba", name: "Alibaba",
		docsURL:      "https://www.alibabacloud.com/help/en/model-studio/models",
		modelsdev:    "alibaba",
		openrouter:   []string{"qwen"},
		catalogLists: true,
		ownPrefixes:  []string{"qwen", "qwq", "qvq"},
	}
	zai = &vendor{
		id: "zai", name: "Z.ai",
		docsURL:      "https://docs.z.ai/guides/overview/pricing",
		modelsdev:    "zhipuai",
		openrouter:   []string{"z-ai"},
		catalogLists: true,
		ownPrefixes:  []string{"glm"},
	}
	minimax = &vendor{
		id: "minimax", name: "MiniMax",
		docsURL:      "https://platform.minimax.io/docs/guides/models-intro",
		modelsdev:    "minimax",
		openrouter:   []string{"minimax"},
		catalogLists: true,
		ownPrefixes:  []string{"minimax", "abab"},
	}
	meta = &vendor{
		id: "meta", name: "Meta",
		docsURL:      "https://dev.meta.ai/docs",
		modelsdev:    "meta",
		openrouter:   []string{"meta", "meta-llama"},
		catalogLists: true,
		ownPrefixes:  []string{"llama", "muse"},
	}
)
