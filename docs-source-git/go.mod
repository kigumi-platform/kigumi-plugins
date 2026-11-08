module kigumi.sadman.xyz/kigumi-plugins/docs-source-git

go 1.27

replace kigumi.sadman.xyz/kigumi/spec => ../../kigumi/spec

require (
	kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
	kigumi.sadman.xyz/kigumi/spec v0.0.0-00010101000000-000000000000
)

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
