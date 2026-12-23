# Cloud sync

Settings -> Agent network -> Cloud sync stores prompts, global agents and skills in the owner's a2gent.net account, so they can be restored or shared between machines. Sync is manual: every upload and download is started by the user.

## What is synced

| Kind | Content | Key |
|---|---|---|
| `prompt` | Prompt settings from the `cloudPrompts` allow-list | setting key |
| `agent` | Global agents (no project binding): effective definition as `agent.yaml` without `local`, plus the files of the definition folder | agent ID |
| `skill` | Skills from the skills folder (`<Soul>/skills` when none is configured) and from each agent's `skills/` folder | `<skill>` or `<agent>/<skill>` |

Never uploaded: dot files (`.env`, `.git`), symlinks, `node_modules`, `__pycache__`, machine-specific `local` bindings, any setting outside the allow-list. Items above 20 MB raw or 9 MB packed are refused (nginx in front of Square accepts 10 MB).

Text inside prompts, agents and skills is uploaded as is and stored unencrypted, so do not keep credentials there.

## How changes are detected

`<data>/cloud-sync.json` remembers the content hash of each item after its last sync, per account. Comparing it with the local and the cloud hash tells which side changed. If both did, the item is a conflict and needs an explicit overwrite. Square also rejects an upload when its stored hash differs from the one the client last saw.

## Preview

`GET /cloud-sync/files?kind=&key=` returns the files of one item with their local and cloud text and what a download would do to each of them (`added`, `changed`, `removed`). It changes nothing. Without the cloud it still returns the local files, unless `download=1` asks for a download preview, which then fails. Caesar uses it to read an item (click its name) and to show every download before it starts. Binary files and files above 512 KB are listed without contents.

Actions carry the `cloud_hash` the user has seen, so a version uploaded in the meantime is refused instead of being installed unseen.

## Where the data lives

Items are stored on the Square server in the account shown in the page header. To restore them on another computer, register its agent under the same account and press Download on the same page. a2gent.net has no page for them yet.

Before a download replaces local files, the previous version is saved to `<data>/backups/cloud-sync/*.tar.gz`.

## Access

Square endpoints `/agents/me/config-items` accept the API key of an approved, active agent and are scoped to its owner. All approved agents of one owner share the same items, including child agents with their own key. Downloaded agents and skills contain scripts that run on the host, so check who uploaded an item before downloading it.
