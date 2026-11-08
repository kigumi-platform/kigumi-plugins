module kigumi.sadman.xyz/kigumi-plugins/docs

go 1.27

require (
	github.com/alecthomas/chroma/v2 v2.27.0
	github.com/kljensen/snowball v0.10.0
	github.com/yuin/goldmark v1.8.7
	gopkg.in/yaml.v3 v3.0.1
	kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
	kigumi.sadman.xyz/kigumi/spec v0.0.0-00010101000000-000000000000
)

require (
	github.com/dlclark/regexp2/v2 v2.2.1 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
)

replace kigumi.sadman.xyz/kigumi/spec => ../../kigumi/spec

replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
