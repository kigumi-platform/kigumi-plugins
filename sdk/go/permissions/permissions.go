// Package permissions names the permissions the capabilities' contracts
// declare (x-kigumi-permissions), which every provider of the capability
// checks in the same sense and none declares in its manifest. A test keeps
// them the contracts' own. A plugin's own permissions are named for it
// (<plugin>.<resource>.<verb>), from its configured name, and declared in
// its manifest.
package permissions

// catalog.v1's.
const (
	CatalogEntityRead     = "catalog.entity.read"
	CatalogEntityDiscover = "catalog.entity.discover"
	CatalogProblemsRead   = "catalog.problems.read"
)

// cdevents.v1's, on the entity a delivery event is about.
const (
	CDEventsEventCreate = "cdevents.event.create"
	CDEventsEventRead   = "cdevents.event.read"
)

// deployment-source.v1's.
const DeploymentSourceHistoryRead = "deployment-source.history.read"

// scm.v1's: forwarding and reading git hosts' events (global), and a
// Repository's pull requests and commit statuses.
const (
	ScmEventCreate     = "scm.event.create"
	ScmEventRead       = "scm.event.read"
	ScmPullRequestRead = "scm.pullrequest.read"
	ScmStatusCreate    = "scm.status.create"
)

// registry.v1's: forwarding and reading artifact registries' events
// (global).
const (
	RegistryEventCreate = "registry.event.create"
	RegistryEventRead   = "registry.event.read"
)

// registry.v1's, on the oci Repository whose tags are read.
const RegistryTagRead = "registry.tag.read"

// registry.v1's for plugins (global): the digest any image's tag has.
const RegistryImageRead = "registry.image.read"

// secrets.v1's, on the SecretStore the secrets are in: which there are and
// how they are, never a value.
const SecretsSecretDiscover = "secrets.secret.discover"

// software-source.v1's: all the software found in an entity, and, for
// plugins (global), in any image.
const (
	SoftwareSourceSoftwareRead = "software-source.software.read"
	SoftwareSourceImageRead    = "software-source.image.read"
)

// security-source.v1's: the security problems tools found in an entity, and,
// for plugins (global), in any image.
const (
	SecuritySourceFindingRead = "security-source.finding.read"
	SecuritySourceImageRead   = "security-source.image.read"
)

// workflow.v1's, on the entity a run is of.
const (
	WorkflowRunRead   = "workflow.run.read"
	WorkflowLogRead   = "workflow.log.read"
	WorkflowRunStart  = "workflow.run.start"
	WorkflowRunStop   = "workflow.run.stop"
	WorkflowRunDelete = "workflow.run.delete"
	WorkflowWaitUse   = "workflow.wait.use"
)

// Contract is every permission above.
var Contract = []string{
	CatalogEntityRead, CatalogEntityDiscover, CatalogProblemsRead,
	CDEventsEventCreate, CDEventsEventRead,
	DeploymentSourceHistoryRead,
	ScmEventCreate, ScmEventRead, ScmPullRequestRead, ScmStatusCreate,
	RegistryEventCreate, RegistryEventRead, RegistryTagRead, RegistryImageRead,
	SecretsSecretDiscover,
	SoftwareSourceSoftwareRead, SoftwareSourceImageRead,
	SecuritySourceFindingRead, SecuritySourceImageRead,
	WorkflowRunRead, WorkflowLogRead, WorkflowRunStart, WorkflowRunStop, WorkflowRunDelete, WorkflowWaitUse,
}
