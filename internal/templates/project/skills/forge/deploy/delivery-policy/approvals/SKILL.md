---
name: deploy/delivery-policy/approvals
description: `delivery_policy.approvals = forge.Approvals {…}` — how many distinct people must approve a promotion to an env (one-person approval, the two-person rule), who may approve (`approvers`, `approver_roles`), the four-eyes rule (`requester_counts = False`), how long a request stays open (`expires`), rollbacks (`exempt_rollback`), the CLI that decides a request (`forge env approvals`, `forge env approve`, `forge env deny`, `forge env deploy --wait`) and its exit codes, and what forge refuses. Enforced by a control plane that advertises `enforces-approvals`; declared only until then. Use to require a second person before prod.
---

# Approvals

`required` counts distinct people, the requester included.

- `required = 1` (the default): **one-person approval.** The requester's own
  authorization is the approval. This is what a single-owner org wants, and what
  Reliant's own prod uses.
- `required = 2` (up to 5): the **two-person rule.** It needs `approvers`: the
  org members who may approve, at least `required` of them, or
  `approver_roles`. Declaring it with neither (or fewer approvers than
  `required` and no roles) is refused at render, because nobody could ever
  satisfy it.

**Who enforces it.** A control plane that advertises `enforces-approvals`
judges the rule in the promotion's transaction (below). One that does not
cannot: forge refuses to declare any of the rules in `enforce` there, and
refuses them in any mode to a control plane that cannot read them, so they are
**declared only** until it is upgraded (`forge env approvals` says so, exit 1).
An env with no control plane cannot enforce them at all (no server can hold a
pending approval); ask your own system with `approval_hook` (`argv`) instead.

```kcl
approvals = forge.Approvals {
    mode = "enforce"
    required = 1
    requester_counts = False        # four eyes: one person OTHER than the requester
    approver_roles = ["admin"]      # every org admin may approve
    expires = "24h"                 # the default
    exempt_rollback = False         # the default
}
```

- `approver_roles`: org roles (`owner`, `admin`) whose members may approve,
  beside the named `approvers`.
- `requester_counts` (default `True`): `False` means the requester's own
  authorization never counts, so `required = 1` means one other person. It
  needs `approvers` or `approver_roles`.
- `expires` (a duration, default `24h`, at most `720h`): how long a pending
  request and its approvals stay open.
- `exempt_rollback` (default `False`): `True` lets a promotion to a release
  this env already ran with a PASS verdict ship without the quorum.

## What forge refuses

| Declared | Why it is refused |
|---|---|
| `required` > 1 with no `approvers` or `approver_roles`, fewer approvers than `required` and no roles, a duplicate, or mode `off` | nobody could satisfy it, or it would never apply |
| `requester_counts = False` with no `approvers` or `approver_roles` | nobody could approve |
| an `approver_roles` entry other than `owner` / `admin`, or an `expires` that is not a duration or is over `720h` | the rule is unreadable |
| the rules in `enforce` on an env with no `control_plane` | no server exists to hold a pending approval; use `approval_hook` with an `argv` |
| the rules in `enforce` to a control plane that does not advertise `enforces-approvals`, or in any mode to one that cannot read them (refused by `forge env deploy`, not at render) | it would admit every promotion the rule refuses; use `audit` until the control plane is upgraded |

## A promotion that needs approval

On a control plane that enforces the rule, a deploy whose quorum is not met is
refused `promotion_approval_pending` and **nothing is recorded**. The control
plane files a request (or names the one already open for exactly that move, so
a retrying pipeline files one) and the refusal prints it with the command that
approves it:

```
✗ promote refused (promotion_approval_pending): prod needs 2 approvals for v1.4.0
  approval  pa_7f3a (pending): 0 of 2 approval(s) from role admin; the requester does not count (four eyes), expires …
  approve   forge env approve prod pa_7f3a [--note "<why>"]   (a person the rule names; never a pipeline)
  then      re-run this same command to execute it once approved, or add --wait to block until it is decided
```

Exit **4**, like the approval hook's `approval_pending`: declined, nothing
lost, and the same command is the next step (`--json`: `.refusal.approval`
carries the request, its id and state). **Approving does not promote**: once
the quorum is met, the requester's re-run of the SAME deploy (same release,
`--target` scope and `--override-freeze` reason; the approval binds to exactly
that move) executes it, and every other check runs again in that transaction,
so an approval granted before a freeze started does not ship into it.

`forge env deploy … --wait` blocks on the request instead (up to `--timeout`;
unset, until the request expires), and promotes again the moment it is
approved:

| The request ends | Exit |
|---|---|
| approved → the deploy executes, then its health gate as usual | the deploy's own |
| denied, expired, cancelled or failed | 4: nothing promoted; the next deploy asks again |
| superseded (a promote of another move into the env replaced it) | 6 |
| still pending at the deadline | 4, saying how long it waited |

People decide:

```bash
forge env approvals prod                     # open requests: pending, or approved and not yet executed
forge env approvals prod --all --json        # every request (forge.env.approvals/v1)
forge env approvals prod pa_7f3a             # one: rule, decisions, eligible approvers, whether YOU may decide
forge env approve prod pa_7f3a --note "lgtm"
forge env deny prod pa_7f3a --note "not during the incident"   # one deny ends it
forge env approvals prod pa_7f3a --cancel --reason "wrong release"   # its requester, or anyone who may promote there
```

Deciding is a **person's act**: the control plane refuses a machine credential,
software acting for a person, anyone the rule does not name and, under
`requester_counts = False`, the requester (exit 9); forge refuses
`approve` / `deny` under CI, `--actor` or a machine token before asking.
Deciding a request that is no longer pending is exit 1. `forge env status
<env>` lists the env's open requests beside its freeze, and, from a control
plane that serves `GetPromotionReadiness`, the approvals rule declared for the
next promotion and whether that control plane enforces it.
