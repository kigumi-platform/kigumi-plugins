# Defaults and checks

Plugins can fill in what entity files leave out, and check what a schema can't. This page covers what the catalog does with their answers, and how to check files before you merge.

- To write rules for defaults, see [catalog-defaults](../../catalog-defaults/README.md).
- To write rules to check, see [catalog-validation](../../catalog-validation/README.md).
- To check your own plugin's kinds, provide [`entity-validator.v1`](../../../kigumi/spec/capabilities/entity-validator.v1/openapi.yml). To fill in fields, provide [`entity-defaults.v1`](../../../kigumi/spec/capabilities/entity-defaults.v1/openapi.yml).

## Check files

Run this in CI to check files against the running catalog:

```sh
kigumi catalog validate --server https://kigumi.example.com catalog-info.yaml
```

It shows what each file would load as, and what is wrong. Nothing is stored. It reads the files as from a [curated](reference.md#the-same-entity-twice) source, fills in defaults, then runs the validators.

An `error` is something the catalog would report once merged:

- a name given twice among the files;
- a ref to an entity that is neither in the files nor in the catalog;
- a default that was refused;
- a validator's error;
- a defaults provider or validator that can't be asked, since what it would find is unknown.

A `warning` is one of these:

- something the [entity contract](../../../kigumi/docs/catalog-entities.md) calls wrong, including the schemas of `extraKindSchemas`;
- a kind in a selector that the catalog doesn't load, or that several groups have, since it selects nothing. The catalog warns about this on the loaded entity too;
- a validator's warning.

Add `--new` when the files should only add entities. One the catalog already has then counts as a clash. Entities from calendars or sign-ins don't count, since they give way to your files.

### See how far a defaults rule reaches

When a file holds a rule for defaults, the check also tells what it would change on the catalog's other entities, as a note. [catalog-defaults](../../catalog-defaults/README.md#see-what-a-rule-would-change) has an example.

It counts only entities the caller can read. It is left out when a provider can't be asked.

### The API

`POST /api/_cap/catalog.v1/check` takes up to 100 files, 1 MiB together:

```json
{"files": [{"name": "catalog-info.yaml", "content": "apiVersion: kigumi/v1\n..."}]}
```

The [contract](../../../kigumi/spec/capabilities/catalog.v1/openapi.yml) has the answer's fields. An API token with the `read` scope can call it.

For an entity the catalog already has, `existing` gives its `source` and `line`. If the caller can't read that entity, `existing` is empty. So a caller can learn that a name is taken, but nothing about what has it.

## Entity defaults

On each load, the catalog asks every defaults provider which fields to fill in. Queries, filters, relations, permissions and validators then all see the filled-in entity.

- **Only gaps.** A value the entity has always stays. In a map such as `labels`, each key counts on its own. The first provider to fill a field wins, in the order core lists them.
- **People can see it.** The entity's page marks the field with a small "default". Its tooltip names the plugin and the rule, and links to the rule for those who can read it. The Source view shows the file as written, and how many fields were filled in.
- **Short refs work.** `spec.owner: admins` becomes a full ref, as in a file.

### What can't be filled in

These are refused, with an error on the entity that names the field, plugin and rule:

- fields other than `metadata.labels`, `annotations`, `title`, `description`, `tags`, `links`, `access`, and anything under `spec`;
- a `null`, or a label or annotation that isn't a string;
- a [guarded field](#fields-only-global-rules-can-fill-in) from a team's rule.

**Rules and policies are never filled in.** Kinds in a group ending in `.kigumi`, such as `policy.rbac.kigumi`, stay exactly as written. The catalog doesn't send them to be filled in. Providers can still read their own rules.

### Fields only global rules can fill in

Some fields decide who can read an entity, whom a group's access reaches, or what a change freeze stops. A team's rule must not hand its entities to someone else, or put people in a group.

So the catalog fills these in only from a rule in one of its [`globalNamespaces`](../README.md#global-namespaces), or from a provider's own configuration:

- `metadata.access`;
- refs to an owner, group, member, system, domain, parent, environment or component that contains the entity. Examples are `spec.owner`, `spec.system`, `spec.environment`, `spec.instanceOf`, a Group's `spec.members` and `spec.parent`, and a User's `spec.memberOf`.

Kinds from `extraKindSchemas` are guarded in the same way, by the relation their schema gives a field. If the ref is in a list of mappings, the whole list is guarded.

Labels aren't guarded, even when a policy reads them. A team's rule fills in only its own namespace, where the team could write them anyway.

### When a provider is down

- An entity that hasn't changed keeps the provider's last answer, marked `stale`. Fields that permissions rely on don't disappear.
- An entity without a last answer gets none of its defaults.
- The catalog shows one problem that counts both.

A provider that is still starting is not a problem. It is asked again a few seconds later. Until every provider has answered once, the catalog isn't [`complete`](reference.md#while-the-catalog-starts).

If core can't list the providers, their last answers stay, with the problem `cannot list entity-defaults providers`.

### How providers are asked

For each load, the catalog sends:

- the entities as their source has them, with full refs and no relations, up to 1000 at a time;
- every entity of the kinds the provider works from, its `inputs`, such as `DefaultRule`;
- the `globalNamespaces`.

Each call can take 15 seconds. Instances come last, with what they take from their component [already filled in](kinds.md#instance).

An answer is kept for as long as the entity and the inputs don't change, so a load where one file changed sends one entity. A provider whose own configuration changes takes effect when an entity or input does, or when the catalog restarts or gets a new config.

A provider's own problems, such as a rule that doesn't parse, show on the entity they name. The same problem shows once.

During a [check](#check-files), the provider gets the files' rules in place of the catalog's. If the files hold rules, it gets the catalog's other entities as well. Its problems with those rules then show at their file and line, even when no file holds an entity they fill in.

## Validators

A plugin that owns a kind checks what the schema can't, such as a notification policy that routes to another team's webhook. A validator never blocks an entity. It only reports problems.

The catalog asks after each load, and every minute for what changes on the validator's side. It sends the entities of the kinds the validator names.

**On the entity's page,** a banner counts the problems by severity. Each shows its field, the rule that was broken, the validator, and where the entity is defined. The rule is a link for those who can read it.

**When you check files,** each is one line: `<ref>: <field>: <message> (<validator>, rule <rule>)`.

**When a validator is down,** that is a problem of its own, and its last answer is dropped. One that is still starting is asked again a few seconds later.
