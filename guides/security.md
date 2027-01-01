# Fix what matters first

A common image has hundreds of known vulnerabilities, and most never matter. This guide takes you from scan results to a short list that each team can finish. The [security plugin](../security/README.md#quick-start) has to run.

## 1. Bring in what your tools find

kigumi doesn't scan. It puts together what your tools found, so the same CVE from two scanners is one problem.

| You have | Use |
|---|---|
| A scanner in CI, such as Trivy, Grype or Semgrep | [scan-upload](../scan-upload/README.md) |
| Nothing for images yet | [Scan your images](scan-images.md) |
| SonarQube | [sonarqube](../sonarqube/README.md) |
| Dependency-Track | [dependencytrack](../dependencytrack/README.md) |

Start with images. They change what is urgent the most.

Then open **Security** in the menu, and the tab **Not scanned**. Work on this list first. A service in it isn't safe. Nobody knows.

## 2. Say what production is

The same problem is more urgent where customers are. So set `tier` on your [Environments](../catalog/docs/kinds.md):

```yaml
apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod}
spec:
  owner: platform
  tier: production
```

An Environment without a tier counts as production. Until you set the others, everything looks urgent.

## 3. Decide who sees the problems

Everyone sees how many problems a service has, when they can read it in the catalog. Which ones takes a permission, since the list helps an attacker too. Most companies give it to the team that owns the service: copy [this policy](../security/README.md#who-sees-the-problems).

Then open the page as someone from a team, and check that they see their own problems and no others.

## 4. Start without notifications

Look around first. Nobody is late on the first day: the days to fix a problem start when kigumi first sees it.

```yaml
- name: security
  config:
    notify: {topics: []}
```

Check these before you tell the teams:

- **Fix now** should be short. What is there is known to be attacked, or is a secret in the code. If many services have the same problem, a new base image can solve it for all of them.
- **Fix soon** should fit in a month of normal work. If it doesn't, find what most of it has in common, or change [what counts](../security/README.md#configuration).
- **Not scanned** should have only what you know about.

Remove the lines when this looks right. Each team then gets one summary of what it owns, and [later only what is new](../security/README.md#notifications).

## 5. Say what needs no fix

Some problems can't be used in your service, and some you live with for a while. Write that down instead of ignoring it: **Accept risk** on a problem's page makes the file for you.

It goes through review in your catalog's repository. Everyone can see who decided, why and until when. The team hears two weeks before it ends.

```yaml
apiVersion: security.kigumi/v1
kind: RiskAcceptance
metadata: {name: receipts-xz}
spec:
  owner: payments
  problem: CVE-2027-1234
  appliesTo: {entities: [component:default/receipts]}
  decision: acceptRisk
  reason: It only reads files we write ourselves. The new base image comes in March.
  until: "2027-03-31"
```

Your pull request's CI can [check it](../security/README.md#check-it-before-you-merge) before it is merged.

## 6. Set a standard

A [scorecard](scorecards.md) turns this into a rank for each service. These checks are a good start:

```yaml
checks:
  - id: scanned
    title: All its images are scanned
    level: bronze
    message: Scan its images each night.
    expression: facts.security.scanned
  - id: nothing-late
    title: Nothing is past its due date
    level: silver
    message: Fix what is late on its Security tab.
    expression: facts.security.late == 0
  - id: nothing-soon
    title: Nothing urgent is open
    level: gold
    message: Fix what is at Fix now and Fix soon.
    expression: facts.security.fixNow == 0 && facts.security.fixSoon == 0
```

When a service isn't fully scanned, the last two are unknown, and never passed.

## When a new vulnerability is in the news

1. **Who has it?** Search for the CVE on the tab **Problems** and open it. Or ask on the command line:

    ```sh
    kigumi security problem CVE-2021-44228
    ```

2. **Who can have it?** Look at **Not scanned** there too. A service on neither list was scanned, and is free of it.
3. **Is the scan from after the news?** Scanners learn of a CVE within hours to days. Run [the nightly job](scan-images.md) again by hand.
4. **Is it fixed?** When a team deploys the new image and it is scanned, the service leaves the list. You don't close anything by hand.

## For a report

- **Over time** shows whether the number goes down.
- **Teams** has how each team stood on a day you choose. **Download CSV** there gives you a file for an audit.
- **The audit log** has each accepted risk, from when it counted until it ended.
