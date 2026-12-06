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

// deployment-source.v1's.
const DeploymentSourceHistoryRead = "deployment-source.history.read"

// workflow.v1's, on the entity a run is of.
const (
	WorkflowRunRead       = "workflow.run.read"
	WorkflowLogRead       = "workflow.log.read"
	WorkflowRunStart      = "workflow.run.start"
	WorkflowRunStop       = "workflow.run.stop"
	WorkflowRunDelete     = "workflow.run.delete"
	WorkflowTriggerManage = "workflow.trigger.manage"
)

// Contract is every permission above.
var Contract = []string{
	CatalogEntityRead, CatalogEntityDiscover, CatalogProblemsRead,
	DeploymentSourceHistoryRead,
	WorkflowRunRead, WorkflowLogRead, WorkflowRunStart, WorkflowRunStop, WorkflowRunDelete, WorkflowTriggerManage,
}
