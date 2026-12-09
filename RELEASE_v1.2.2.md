# OdooClaw 1.2.2

Date: 2026-11-30.

Four new generic tools, in the line of dev_view: the model passes parameters and the engine builds its own module, proposes it to the ledger and applies it when asked.

- `dev_report`: model, title, columns, domain and orientation. It generates the QWeb PDF, its action and the optional menu, validating that every column exists.
- `dev_automation`: create or write trigger, watched fields, a condition by domain and one action (write a field, post a message or create an activity). Module Python, no eval and no sudo, with a guard against re-entry.
- `dev_acl`: model, group, read, write, create and unlink permissions, and a record rule by domain.
- `dev_import`: CSV with a column mapping, in create, update or both mode by key, as an install hook, with a savepoint per row and a report in the log.

Certification-cycle fixes:

- Generated modules are proposed with the key the ledger reads (`module`), not `name`.
- `dev_acl` resolves the group against `ir.model.data` before proposing: if the xmlid does not exist, it reports which groups do exist instead of leaving a half validated change.
- `dev_import` verifies the rows after applying: the ledger can say `applied` without the hook having written anything, and that is now detected and reported.
- `dev_import` accepts escaped line breaks in the CSV that arrives from chat.
- The Odoo module exposes `/odooclaw_evolution/api/records` (search and count by domain), which is what lets `dev_acl` and `dev_import` check against Odoo instead of trusting the report.

Verification: build, vet and the whole Go suite green; 20 test functions and 32 subtests for the four tools. Odoo module: 38 tests, 0 failures on Odoo 18 over a clean base, including the 8 of the records endpoint.

Live certification (preview with LFM3 1.7B, dynamic selection of 14 tools, natural message in the chatter of a sale order):

- ACL (order 25): "Give read and write permission on the sale order model to the internal users group". `dev_acl` enters offered=14, is called without the user naming the tool, resolves `base.group_user`, the EVO-0224 change ends applied and a real `ir.model.access` row with read and write appears. Clean rollback: the row disappears.
- IMPORT (order 28): "Import these customers from CSV: nombre,email / Cliente Final Cinco,cinco@example.com / Cliente Final Seis,seis@example.com". `dev_import` enters offered=14, is called on the first iteration without being named, the EVO-0225 change ends applied with `rows_found=2` and the two partners exist with those emails. Clean rollback: module uninstalled and test partners deleted.
