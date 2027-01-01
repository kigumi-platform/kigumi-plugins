<!-- Made from the plugins' manifests by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this file. -->

# How plugins connect

Plugins never call each other directly. One plugin **provides** a contract, others **use** it, and kigumi core passes the calls on. So you can swap a plugin for any other that provides the same contract.

An arrow goes from what uses a contract to the plugins that provide it. Most plugins also use `catalog.v1` and `permission.v1`, which the pictures leave out. [Contracts](../../kigumi/docs/plugins/contracts.md) in core's docs says what each is for.

Looking for one plugin? See [each plugin's contracts](#each-plugins-contracts).

## Sign-in and access

```mermaid
flowchart TB
    core("<b>kigumi core</b>"):::core
    p_auth_basic_auth_guest_auth_oidc_auth_token("auth-basic<br/>auth-guest<br/>auth-oidc<br/>auth-token"):::plugin
    browser("<b>Browser,<br/>API clients</b>"):::user
    p_auth_token("<b>auth-token</b>"):::plugin
    p_catalog_source_signins("<b>catalog-source-signins</b>"):::plugin

    core -- "auth.v1" --> p_auth_basic_auth_guest_auth_oidc_auth_token
    browser -- "cli-login.v1<br/>token-exchange.v1" --> p_auth_token
    core -- "signin-observer.v1" --> p_catalog_source_signins

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `auth.v1` | [auth-basic](../auth-basic/README.md), [auth-guest](../auth-guest/README.md), [auth-oidc](../auth-oidc/README.md), [auth-token](../auth-token/README.md) | Core |
| `cli-login.v1` | [auth-token](../auth-token/README.md) | Pages and API clients |
| `permission.v1` | [permission-rbac](../permission-rbac/README.md) | Core and most plugins |
| `signin-observer.v1` | [catalog-source-signins](../catalog-source-signins/README.md) | Core |
| `token-exchange.v1` | [auth-token](../auth-token/README.md) | Pages and API clients |

## Catalog

```mermaid
flowchart TB
    p_catalog("<b>catalog</b>"):::plugin
    p_audit_auth_token_calendar_catalog_api_docs_dependencytrack_deployments_docs_end_of_life_event_intake_notify_webhook_registry_scan_upload_scm_scorecards_secrets_security_sonarqube_workflows("audit<br/>auth-token<br/>calendar<br/>catalog-api-docs<br/>dependencytrack<br/>deployments<br/>docs<br/>end-of-life<br/>event-intake<br/>notify-webhook<br/>registry<br/>scan-upload<br/>scm<br/>scorecards<br/>secrets<br/>security<br/>sonarqube<br/>workflows"):::plugin
    p_workflow_dagu("<b>workflow-dagu</b>"):::plugin
    p_catalog_source_fs_catalog_source_git_catalog_source_ical_catalog_source_signins("catalog-source-fs<br/>catalog-source-git<br/>catalog-source-ical<br/>catalog-source-signins"):::plugin
    p_catalog_defaults("<b>catalog-defaults</b>"):::plugin
    p_event_intake_notifications_notify_webhook_permission_rbac_secrets_workflow_dagu_workflows("event-intake<br/>notifications<br/>notify-webhook<br/>permission-rbac<br/>secrets<br/>workflow-dagu<br/>workflows"):::plugin

    p_catalog -- "catalog-entity-ui.v1" --> p_audit_auth_token_calendar_catalog_api_docs_dependencytrack_deployments_docs_end_of_life_event_intake_notify_webhook_registry_scan_upload_scm_scorecards_secrets_security_sonarqube_workflows
    p_workflow_dagu -- "catalog-entity-ui.v1" --> p_audit_auth_token_calendar_catalog_api_docs_dependencytrack_deployments_docs_end_of_life_event_intake_notify_webhook_registry_scan_upload_scm_scorecards_secrets_security_sonarqube_workflows
    p_catalog -- "catalog-source.v1" --> p_catalog_source_fs_catalog_source_git_catalog_source_ical_catalog_source_signins
    p_catalog -- "entity-defaults.v1" --> p_catalog_defaults
    p_event_intake_notifications_notify_webhook_permission_rbac_secrets_workflow_dagu_workflows -- "entity-status.v1" --> p_catalog

    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

```mermaid
flowchart TB
    p_catalog("<b>catalog</b>"):::plugin
    p_auth_token_catalog_validation_end_of_life_event_intake_notifications_notify_webhook_permission_rbac_scorecards_secrets_security_workflow_dagu_workflows("auth-token<br/>catalog-validation<br/>end-of-life<br/>event-intake<br/>notifications<br/>notify-webhook<br/>permission-rbac<br/>scorecards<br/>secrets<br/>security<br/>workflow-dagu<br/>workflows"):::plugin
    p_scorecards("<b>scorecards</b>"):::plugin
    p_catalog_dependencytrack_deployments_docs_end_of_life_security_sonarqube_workflows("catalog<br/>dependencytrack<br/>deployments<br/>docs<br/>end-of-life<br/>security<br/>sonarqube<br/>workflows"):::plugin
    browser("<b>Browser,<br/>API clients</b>"):::user
    p_security("<b>security</b>"):::plugin
    p_dependencytrack_scan_upload_sonarqube("dependencytrack<br/>scan-upload<br/>sonarqube"):::plugin
    p_end_of_life("<b>end-of-life</b>"):::plugin
    p_registry_scan_upload_software_source_prometheus("registry<br/>scan-upload<br/>software-source-prometheus"):::plugin

    p_catalog -- "entity-validator.v1" --> p_auth_token_catalog_validation_end_of_life_event_intake_notifications_notify_webhook_permission_rbac_scorecards_secrets_security_workflow_dagu_workflows
    p_scorecards -- "fact-source.v1" --> p_catalog_dependencytrack_deployments_docs_end_of_life_security_sonarqube_workflows
    browser -- "scorecard.v1" --> p_scorecards
    p_security -- "security-source.v1" --> p_dependencytrack_scan_upload_sonarqube
    p_end_of_life -- "software-source.v1" --> p_registry_scan_upload_software_source_prometheus

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `catalog-entity-ui.v1` | [audit](../audit/README.md), [auth-token](../auth-token/README.md), [calendar](../calendar/README.md), [catalog-api-docs](../catalog-api-docs/README.md), [dependencytrack](../dependencytrack/README.md), [deployments](../deployments/README.md), [docs](../docs/README.md), [end-of-life](../end-of-life/README.md), [event-intake](../event-intake/README.md), [notify-webhook](../notify-webhook/README.md), [registry](../registry/README.md), [scan-upload](../scan-upload/README.md), [scm](../scm/README.md), [scorecards](../scorecards/README.md), [secrets](../secrets/README.md), [security](../security/README.md), [sonarqube](../sonarqube/README.md), [workflows](../workflows/README.md) | [catalog](../catalog/README.md), [workflow-dagu](../workflow-dagu/README.md) |
| `catalog-source.v1` | [catalog-source-fs](../catalog-source-fs/README.md), [catalog-source-git](../catalog-source-git/README.md), [catalog-source-ical](../catalog-source-ical/README.md), [catalog-source-signins](../catalog-source-signins/README.md) | [catalog](../catalog/README.md) |
| `catalog.v1` | [catalog](../catalog/README.md) | Core and most plugins |
| `entity-defaults.v1` | [catalog-defaults](../catalog-defaults/README.md) | [catalog](../catalog/README.md) |
| `entity-status.v1` | [catalog](../catalog/README.md) | [event-intake](../event-intake/README.md), [notifications](../notifications/README.md), [notify-webhook](../notify-webhook/README.md), [permission-rbac](../permission-rbac/README.md), [secrets](../secrets/README.md), [workflow-dagu](../workflow-dagu/README.md), [workflows](../workflows/README.md) |
| `entity-validator.v1` | [auth-token](../auth-token/README.md), [catalog-validation](../catalog-validation/README.md), [end-of-life](../end-of-life/README.md), [event-intake](../event-intake/README.md), [notifications](../notifications/README.md), [notify-webhook](../notify-webhook/README.md), [permission-rbac](../permission-rbac/README.md), [scorecards](../scorecards/README.md), [secrets](../secrets/README.md), [security](../security/README.md), [workflow-dagu](../workflow-dagu/README.md), [workflows](../workflows/README.md) | [catalog](../catalog/README.md) |
| `fact-source.v1` | [catalog](../catalog/README.md), [dependencytrack](../dependencytrack/README.md), [deployments](../deployments/README.md), [docs](../docs/README.md), [end-of-life](../end-of-life/README.md), [security](../security/README.md), [sonarqube](../sonarqube/README.md), [workflows](../workflows/README.md) | [scorecards](../scorecards/README.md) |
| `scorecard.v1` | [scorecards](../scorecards/README.md) | Pages and API clients |
| `security-source.v1` | [dependencytrack](../dependencytrack/README.md), [scan-upload](../scan-upload/README.md), [sonarqube](../sonarqube/README.md) | [security](../security/README.md), pages and API clients |
| `software-source.v1` | [registry](../registry/README.md), [scan-upload](../scan-upload/README.md), [software-source-prometheus](../software-source-prometheus/README.md) | [end-of-life](../end-of-life/README.md) |

## Workflows and delivery

```mermaid
flowchart TB
    p_workflows("<b>workflows</b>"):::plugin
    p_event_intake_scm("event-intake<br/>scm"):::plugin
    p_dependencytrack_deployments_end_of_life_security("dependencytrack<br/>deployments<br/>end-of-life<br/>security"):::plugin
    p_deployment_source_argocd_deployment_source_workflows("deployment-source-argocd<br/>deployment-source-workflows"):::plugin
    p_dependencytrack_end_of_life_security_workflows("dependencytrack<br/>end-of-life<br/>security<br/>workflows"):::plugin
    p_registry("<b>registry</b>"):::plugin

    p_workflows -- "cdevents.v1<br/>scm.v1" --> p_event_intake_scm
    p_dependencytrack_deployments_end_of_life_security -- "deployment-source.v1" --> p_deployment_source_argocd_deployment_source_workflows
    p_dependencytrack_end_of_life_security_workflows -- "registry.v1" --> p_registry

    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

```mermaid
flowchart TB
    p_deployment_source_workflows("<b>deployment-source-workflows</b>"):::plugin
    p_workflow_dagu("<b>workflow-dagu</b>"):::plugin
    p_workflows("<b>workflows</b>"):::plugin

    p_deployment_source_workflows -- "workflow.v1" --> p_workflow_dagu
    p_workflows -- "workflow.v1" --> p_workflow_dagu

    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `cdevents.v1` | [event-intake](../event-intake/README.md) | [workflows](../workflows/README.md), pages and API clients |
| `deployment-source.v1` | [deployment-source-argocd](../deployment-source-argocd/README.md), [deployment-source-workflows](../deployment-source-workflows/README.md) | [dependencytrack](../dependencytrack/README.md), [deployments](../deployments/README.md), [end-of-life](../end-of-life/README.md), [security](../security/README.md) |
| `registry.v1` | [registry](../registry/README.md) | [dependencytrack](../dependencytrack/README.md), [end-of-life](../end-of-life/README.md), [security](../security/README.md), [workflows](../workflows/README.md), pages and API clients |
| `scm.v1` | [scm](../scm/README.md) | [workflows](../workflows/README.md), pages and API clients |
| `workflow.v1` | [workflow-dagu](../workflow-dagu/README.md) | [deployment-source-workflows](../deployment-source-workflows/README.md), [workflows](../workflows/README.md) |

## Secrets

```mermaid
flowchart TB
    p_secrets("<b>secrets</b>"):::plugin
    p_secret_store_vault("<b>secret-store-vault</b>"):::plugin
    p_workflow_dagu("<b>workflow-dagu</b>"):::plugin
    p_workflows("<b>workflows</b>"):::plugin

    p_secrets -- "secret-store.v1" --> p_secret_store_vault
    p_workflow_dagu -- "secrets.v1" --> p_secrets
    p_workflows -- "secrets.v1" --> p_secrets

    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `secret-store.v1` | [secret-store-vault](../secret-store-vault/README.md) | [secrets](../secrets/README.md) |
| `secrets.v1` | [secrets](../secrets/README.md) | [workflow-dagu](../workflow-dagu/README.md), [workflows](../workflows/README.md) |

## Docs

```mermaid
flowchart TB
    p_docs("<b>docs</b>"):::plugin
    p_diagram_d2("<b>diagram-d2</b>"):::plugin
    p_docs_source_fs_docs_source_git("docs-source-fs<br/>docs-source-git"):::plugin

    p_docs -- "diagram.v1" --> p_diagram_d2
    p_docs -- "docs-source.v1" --> p_docs_source_fs_docs_source_git

    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `diagram.v1` | [diagram-d2](../diagram-d2/README.md) | [docs](../docs/README.md) |
| `docs-source.v1` | [docs-source-fs](../docs-source-fs/README.md), [docs-source-git](../docs-source-git/README.md) | [docs](../docs/README.md) |

## Notifications and calendar

```mermaid
flowchart TB
    p_calendar("<b>calendar</b>"):::plugin
    p_calendar_end_of_life_notifications_security("calendar<br/>end-of-life<br/>notifications<br/>security"):::plugin
    browser("<b>Browser,<br/>API clients</b>"):::user
    p_notifications("<b>notifications</b>"):::plugin
    p_notify_email_notify_webhook("notify-email<br/>notify-webhook"):::plugin
    p_auth_token_end_of_life_scorecards_secrets_security_workflow_dagu_workflows("auth-token<br/>end-of-life<br/>scorecards<br/>secrets<br/>security<br/>workflow-dagu<br/>workflows"):::plugin

    p_calendar -- "calendar-source.v1" --> p_calendar_end_of_life_notifications_security
    browser -- "inbox.v1" --> p_notifications
    p_notifications -- "notify-channel.v1" --> p_notify_email_notify_webhook
    p_auth_token_end_of_life_scorecards_secrets_security_workflow_dagu_workflows -- "notify.v1" --> p_notifications

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `calendar-source.v1` | [calendar](../calendar/README.md), [end-of-life](../end-of-life/README.md), [notifications](../notifications/README.md), [security](../security/README.md) | [calendar](../calendar/README.md) |
| `inbox.v1` | [notifications](../notifications/README.md) | Pages and API clients |
| `notify-channel.v1` | [notify-email](../notify-email/README.md), [notify-webhook](../notify-webhook/README.md) | [notifications](../notifications/README.md) |
| `notify.v1` | [notifications](../notifications/README.md) | [auth-token](../auth-token/README.md), [end-of-life](../end-of-life/README.md), [scorecards](../scorecards/README.md), [secrets](../secrets/README.md), [security](../security/README.md), [workflow-dagu](../workflow-dagu/README.md), [workflows](../workflows/README.md) |

## User interface

```mermaid
flowchart TB
    browser("<b>Browser,<br/>API clients</b>"):::user
    p_deployments_end_of_life_notifications_scorecards_security_workflows("deployments<br/>end-of-life<br/>notifications<br/>scorecards<br/>security<br/>workflows"):::plugin
    p_workflow_dagu("<b>workflow-dagu</b>"):::plugin
    p_audit_catalog_picker_static_secrets_workflows("audit<br/>catalog<br/>picker-static<br/>secrets<br/>workflows"):::plugin
    p_workflows("<b>workflows</b>"):::plugin
    core("<b>kigumi core</b>"):::core
    p_ui_shell("<b>ui-shell</b>"):::plugin

    browser -- "badge.v1" --> p_deployments_end_of_life_notifications_scorecards_security_workflows
    p_workflow_dagu -- "picker.v1" --> p_audit_catalog_picker_static_secrets_workflows
    p_workflows -- "picker.v1" --> p_audit_catalog_picker_static_secrets_workflows
    core -- "ui.v1" --> p_ui_shell

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `badge.v1` | [deployments](../deployments/README.md), [end-of-life](../end-of-life/README.md), [notifications](../notifications/README.md), [scorecards](../scorecards/README.md), [security](../security/README.md), [workflows](../workflows/README.md) | Pages and API clients |
| `picker.v1` | [audit](../audit/README.md), [catalog](../catalog/README.md), [picker-static](../picker-static/README.md), [secrets](../secrets/README.md), [workflows](../workflows/README.md) | [workflow-dagu](../workflow-dagu/README.md), [workflows](../workflows/README.md), pages and API clients |
| `ui.v1` | [ui-shell](../ui-shell/README.md) | Core |

## Audit

```mermaid
flowchart TB
    core("<b>kigumi core</b>"):::core
    p_audit_audit_sink_http_audit_sink_s3_audit_sink_syslog("audit<br/>audit-sink-http<br/>audit-sink-s3<br/>audit-sink-syslog"):::plugin

    core -- "audit-sink.v1" --> p_audit_audit_sink_http_audit_sink_s3_audit_sink_syslog

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

| Contract | Provided by | Used by |
|---|---|---|
| `audit-sink.v1` | [audit](../audit/README.md), [audit-sink-http](../audit-sink-http/README.md), [audit-sink-s3](../audit-sink-s3/README.md), [audit-sink-syslog](../audit-sink-syslog/README.md) | Core |

## Each plugin's contracts

What each plugin gives and takes. It is degraded without what it **needs**. What it **can use** adds to what it does, when a plugin for it is there.

| Plugin | Provides | Needs | Can use |
|---|---|---|---|
| [api-docs](../api-docs/README.md) | — | — | — |
| [audit](../audit/README.md) | `audit-sink.v1`, `catalog-entity-ui.v1`, `picker.v1` | `permission.v1` | — |
| [audit-sink-http](../audit-sink-http/README.md) | `audit-sink.v1` | — | — |
| [audit-sink-s3](../audit-sink-s3/README.md) | `audit-sink.v1` | — | — |
| [audit-sink-syslog](../audit-sink-syslog/README.md) | `audit-sink.v1` | — | — |
| [auth-basic](../auth-basic/README.md) | `auth.v1` | — | — |
| [auth-guest](../auth-guest/README.md) | `auth.v1` | — | — |
| [auth-oidc](../auth-oidc/README.md) | `auth.v1` | — | — |
| [auth-token](../auth-token/README.md) | `auth.v1`, `catalog-entity-ui.v1`, `cli-login.v1`, `entity-validator.v1`, `token-exchange.v1` | — | `catalog.v1`, `notify.v1`, `permission.v1` |
| [calendar](../calendar/README.md) | `calendar-source.v1`, `catalog-entity-ui.v1` | `catalog.v1` | `calendar-source.v1` |
| [catalog](../catalog/README.md) | `catalog.v1`, `entity-status.v1`, `fact-source.v1`, `picker.v1` | `catalog-source.v1` | `catalog-entity-ui.v1`, `entity-defaults.v1`, `entity-validator.v1`, `permission.v1` |
| [catalog-api-docs](../catalog-api-docs/README.md) | `catalog-entity-ui.v1` | `catalog.v1` | — |
| [catalog-defaults](../catalog-defaults/README.md) | `entity-defaults.v1` | — | — |
| [catalog-source-fs](../catalog-source-fs/README.md) | `catalog-source.v1` | — | — |
| [catalog-source-git](../catalog-source-git/README.md) | `catalog-source.v1` | — | — |
| [catalog-source-ical](../catalog-source-ical/README.md) | `catalog-source.v1` | — | — |
| [catalog-source-signins](../catalog-source-signins/README.md) | `catalog-source.v1`, `signin-observer.v1` | — | — |
| [catalog-validation](../catalog-validation/README.md) | `entity-validator.v1` | `catalog.v1` | — |
| [dependencytrack](../dependencytrack/README.md) | `catalog-entity-ui.v1`, `fact-source.v1`, `security-source.v1` | `catalog.v1`, `permission.v1` | `deployment-source.v1`, `registry.v1` |
| [deployment-source-argocd](../deployment-source-argocd/README.md) | `deployment-source.v1` | `catalog.v1` | `permission.v1` |
| [deployment-source-workflows](../deployment-source-workflows/README.md) | `deployment-source.v1` | `catalog.v1` | `permission.v1`, `workflow.v1` |
| [deployments](../deployments/README.md) | `badge.v1`, `catalog-entity-ui.v1`, `fact-source.v1` | `catalog.v1` | `deployment-source.v1` |
| [diagram-d2](../diagram-d2/README.md) | `diagram.v1` | — | — |
| [docs](../docs/README.md) | `catalog-entity-ui.v1`, `fact-source.v1` | `catalog.v1`, `docs-source.v1` | `diagram.v1` |
| [docs-source-fs](../docs-source-fs/README.md) | `docs-source.v1` | — | — |
| [docs-source-git](../docs-source-git/README.md) | `docs-source.v1` | — | — |
| [end-of-life](../end-of-life/README.md) | `badge.v1`, `calendar-source.v1`, `catalog-entity-ui.v1`, `entity-validator.v1`, `fact-source.v1` | `catalog.v1` | `deployment-source.v1`, `notify.v1`, `permission.v1`, `registry.v1`, `software-source.v1` |
| [event-intake](../event-intake/README.md) | `catalog-entity-ui.v1`, `cdevents.v1`, `entity-validator.v1` | `catalog.v1`, `permission.v1` | `entity-status.v1` |
| [notifications](../notifications/README.md) | `badge.v1`, `calendar-source.v1`, `entity-validator.v1`, `inbox.v1`, `notify.v1` | — | `catalog.v1`, `entity-status.v1`, `notify-channel.v1`, `permission.v1` |
| [notify-email](../notify-email/README.md) | `notify-channel.v1` | — | — |
| [notify-webhook](../notify-webhook/README.md) | `catalog-entity-ui.v1`, `entity-validator.v1`, `notify-channel.v1` | `catalog.v1` | `entity-status.v1`, `permission.v1` |
| [permission-rbac](../permission-rbac/README.md) | `entity-validator.v1`, `permission.v1` | — | `catalog.v1`, `entity-status.v1` |
| [picker-static](../picker-static/README.md) | `picker.v1` | — | — |
| [registry](../registry/README.md) | `catalog-entity-ui.v1`, `registry.v1`, `software-source.v1` | `catalog.v1`, `permission.v1` | — |
| [scan-upload](../scan-upload/README.md) | `catalog-entity-ui.v1`, `security-source.v1`, `software-source.v1` | `catalog.v1`, `permission.v1` | — |
| [scm](../scm/README.md) | `catalog-entity-ui.v1`, `scm.v1` | `catalog.v1`, `permission.v1` | — |
| [scorecards](../scorecards/README.md) | `badge.v1`, `catalog-entity-ui.v1`, `entity-validator.v1`, `scorecard.v1` | `catalog.v1` | `fact-source.v1`, `notify.v1`, `permission.v1` |
| [secret-store-vault](../secret-store-vault/README.md) | `secret-store.v1` | `catalog.v1` | — |
| [secrets](../secrets/README.md) | `catalog-entity-ui.v1`, `entity-validator.v1`, `picker.v1`, `secrets.v1` | `catalog.v1` | `entity-status.v1`, `notify.v1`, `permission.v1`, `secret-store.v1` |
| [security](../security/README.md) | `badge.v1`, `calendar-source.v1`, `catalog-entity-ui.v1`, `entity-validator.v1`, `fact-source.v1` | `catalog.v1` | `deployment-source.v1`, `notify.v1`, `permission.v1`, `registry.v1`, `security-source.v1` |
| [software-source-prometheus](../software-source-prometheus/README.md) | `software-source.v1` | `catalog.v1` | `permission.v1` |
| [sonarqube](../sonarqube/README.md) | `catalog-entity-ui.v1`, `fact-source.v1`, `security-source.v1` | `catalog.v1`, `permission.v1` | — |
| [ui-shell](../ui-shell/README.md) | `ui.v1` | — | — |
| [workflow-dagu](../workflow-dagu/README.md) | `entity-validator.v1`, `workflow.v1` | `catalog.v1` | `catalog-entity-ui.v1`, `entity-status.v1`, `notify.v1`, `permission.v1`, `picker.v1`, `secrets.v1` |
| [workflows](../workflows/README.md) | `badge.v1`, `catalog-entity-ui.v1`, `entity-validator.v1`, `fact-source.v1`, `picker.v1` | `catalog.v1`, `workflow.v1` | `cdevents.v1`, `entity-status.v1`, `notify.v1`, `permission.v1`, `picker.v1`, `registry.v1`, `scm.v1`, `secrets.v1` |
