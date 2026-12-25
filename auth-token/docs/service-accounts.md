# Service accounts

A pipeline shouldn't call kigumi as the person who set it up. Their access is too broad, and the pipeline breaks when they leave. Give it a service account instead: an identity of its own, which a team looks after.

If your CI platform signs ID tokens, as GitHub Actions and GitLab do, also read [Exchanging CI tokens](ci-tokens.md). The pipeline then needs no stored token.

## Set one up

1. **Declare the account** in the catalog, reviewed like any other change:

   ```yaml
   apiVersion: kigumi/v1
   kind: ServiceAccount
   metadata: { name: deploy-bot, title: Deploy bot }
   spec:
     owner: dev
     memberOf: [deployers]
   ```

   `spec.owner` is the team that looks after it. `spec.memberOf` is the groups whose access it gets. Owning an account doesn't give the account your access. The account must be in the `default` namespace.

2. **Grant it access** as you would a person. Its groups' bindings apply, and a RoleBinding can name it as `serviceaccount:default/deploy-bot`.

3. **Make a token.** Open **Service account tokens** in Settings (user menu), pick the account and choose **New token**. You must be in the owning group, have `auth-token.service-account-tokens.create`, and have signed in recently.

**Make one token per pipeline,** with a short lifetime, and [limit it](access.md#limit-a-token) to what the pipeline does. Each token records who made it, and revoking one stops only that pipeline.

## How its tokens behave

- **They act as the account,** with the groups the catalog gives it now. They never act as the person who made them, and don't stop when that person leaves.
- **They belong to the owning team.** Any member can see, rename and revoke them, even without the permission to make tokens. Nobody else finds them, except people with `auth-token.tokens.manage`, who can see, revoke and make them.
- **They still expire,** and stop when unused for `maxIdleDays`.

When the account or its owner group is gone from the catalog, kigumi refuses its tokens within 30 seconds. After an hour they end for good, as **Account removed**. An account made later under the same name never brings them back.

## Find an account's tokens

**Service account tokens** lists only the accounts your groups own. Administrators find any account's on **API tokens** under Administration. Filter by **Service accounts** and pick the account, then revoke one token or all of them.

## For plugin authors

Only one sign-in plugin can hand over service accounts (`auth.serviceAccounts` in its manifest). This one does.
