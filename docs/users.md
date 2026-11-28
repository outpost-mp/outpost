# Users and permissions

Outpost has named accounts (new in 1.0.0). A controller upgraded from 0.x has one **admin** called `admin`
with the password it always had; nothing changes until you add someone.

## Roles

- **Admin**: everything, as before. Adds users, changes settings, manages nodes, models and updates.
- **User**: their own chats, projects, memory and settings; can see the cluster (nodes, models) but not change it.
  Admin-only pages and settings are hidden, and the controller refuses those requests (403).
- One permission, **Paid cloud models**, lets a user spend on Claude or OpenRouter. Off by default; admins always have it.

## Adding someone

**Users** (sidebar, admins only) → name, role → **Add user**. You get a one-time link (valid 24 hours). Send it to
them; opening it lets them choose their own password and signs them in. The same page has **New link** or **Reset
password** (a fresh link; their old password stops working when it is used), **Disable** (signs them out everywhere,
removes their API tokens; their data stays), and a **Recent activity** list (sign-ins, user and permission changes,
tokens; also kept in `audit.log` in the controller data folder, rolled over at 5 MB).

The last active admin cannot be demoted or disabled. Names are not case sensitive. Once there is more than one user
the sign-in page asks for a name as well; with one user it stays password-only.

## Locked out

`sudo outpost reset-password` resets the first admin as before. `sudo outpost reset-password --user NAME` sets
another user's password; with `--clear` it prints a one-time link instead (add your controller's address in front).
`--reset-password` on the controller (clearing everything) refuses when other users exist.

## Where it lives

`users.json` in the controller data folder (PBKDF2 hashes, never plain passwords). `admin.json` is still written and kept
in step with the `admin` account, so rolling back to a 0.x controller keeps your password. API tokens, sessions and
saved data carry an owner; anything saved before 1.0.0 belongs to `admin`.

Untested: Safari and Firefox, a real multi-person household, rollback to 0.x with several users (the others are ignored there).
