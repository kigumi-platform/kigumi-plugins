module kigumi.sadman.xyz/kigumi-plugins/docs

go 1.27

require (
	github.com/alecthomas/chroma/v2 v2.27.0
	github.com/kljensen/snowball v0.10.0
	github.com/yuin/goldmark v1.8.7
	gopkg.in/yaml.v3 v3.0.1
	kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
	kigumi.sadman.xyz/kigumi/spec v0.0.0
)

require (
	cel.dev/cel-go v0.33.2 // indirect
	cel.dev/expr v0.25.1 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/dlclark/regexp2/v2 v2.2.1 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	go.yaml.in/yaml/v3 v3.0.4 // indirect
	golang.org/x/exp v0.0.0-20240823005443-9b4947da3948 // indirect
	golang.org/x/text v0.22.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20240826202546-f6391c0de4c7 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20240826202546-f6391c0de4c7 // indirect
	google.golang.org/protobuf v1.36.10 // indirect
)

replace kigumi.sadman.xyz/kigumi/spec => ../../kigumi/spec

replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
