module kigumi.sadman.xyz/kigumi-plugins/calendar

go 1.27

require (
	github.com/golang-jwt/jwt/v5 v5.3.1
	kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
	kigumi.sadman.xyz/kigumi/spec v0.0.0
)

require (
	cel.dev/cel-go v0.33.2 // indirect
	cel.dev/expr v0.25.1 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/exp v0.0.0-20240823005443-9b4947da3948 // indirect
	golang.org/x/text v0.42.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20240826202546-f6391c0de4c7 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20240826202546-f6391c0de4c7 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace kigumi.sadman.xyz/kigumi/spec => ../../kigumi/spec

replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
