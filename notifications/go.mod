module kigumi.sadman.xyz/kigumi-plugins/notifications

go 1.27

require (
	github.com/golang-jwt/jwt/v5 v5.3.1
	kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
	kigumi.sadman.xyz/kigumi/spec v0.0.0
)

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace kigumi.sadman.xyz/kigumi/spec => ../../kigumi/spec

replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
