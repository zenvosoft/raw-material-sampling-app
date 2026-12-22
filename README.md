# Raw Material Sampling App

Plans the sampling of every delivery, records the tests, and keeps the lot in quarantine until quality has decided. The program says which containers to open, how much to take from each, and which tests can be accepted from the supplier's certificate.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by unit tests of the calculations and an automated run through its pages, forms and API with test data. It has not been used in production, and labels were not tested on a real label printer or scanner.

## Features

- **Sampling plans**: every container, square root of N, a fixed number, a percentage, or your own table with acceptance numbers.
- **Random draw** of the containers. Damaged ones are never drawn. A container that cannot be reached is exchanged for another random one, with a reason.
- **Amount per container** calculated from the tests, the composite and the retained sample. A smaller amount is refused.
- **Tests on every container or on the composite**, as a number with limits or as pass or fail, critical or counted.
- **Reduced testing** after a number of clean lots in a row, with a full test every k-th lot. The program decides the level and says why.
- **Supplier certificates** compared with our own limits and with our own results. A certificate that is not confirmed ends reduced testing.
- **Decision by a second person**: nobody can release a lot they sampled or tested.
- **Retest dates, expiry and retained samples** with reminders.
- **Workload** of the next ten days against the sampling time you have.
- **Labels** with Code 39 barcodes for samples, retained samples and lots.
- **Trends** per test with certificate values, a **supplier record**, CSV export, CSV import of materials, and a JSON API.

## How it works

1. A quality manager enters sampling plans, materials with their tests, and the suppliers approved for each material.
2. A delivery is announced on the page or by the purchasing system, and appears in the workload.
3. At the dock the receiver compares the labels, counts the containers and names damaged ones. The lot goes into quarantine and the containers are drawn.
4. The sampler takes the samples, container by container, and prints the labels.
5. Results and certificate values are entered. The program compares them with the limits that were valid at arrival.
6. A quality manager who took no part decides: release, release with a condition and a deviation number, or reject. The results limit which decision is possible.
7. A stored lot goes back into quarantine for a retest.

## Rules and formulas

- **N** = containers received − damaged ones (and, for a retest, those already empty). At least one container is opened, never more than N.
- **Square root plan** = fixed part + factor × √N, rounded up. With 1 and 1, 40 containers give 8.
- **Amount from each container** = container tests + (composite tests + retained sample) ÷ opened containers, rounded up to 0.1 g.
- **Limits** are included in the accepted range.
- **Container test:** every opened container must pass. If the test is *counted*, as many may fail as the plan accepts.
- **Critical test:** a failure can only end in rejection.
- **Reduced testing** needs an approved supplier for the material, enough clean lots in a row, no long break, and it is not the k-th lot. *Clean* means released without condition and with a confirmed certificate.
- **Certificate confirmed:** |own mean − certificate| is not larger than the difference you allow.
- **Usable today:** released, not past the expiry day, and before the retest day.
- **Retest day** = day of release + months of the material. **Retained until** = expiry, or arrival if there is none, + months in the settings.
- **Workload** = lots × preparation minutes + containers × minutes per container.
- A wrong result is voided with a reason by a quality manager who did not enter it, and stays visible.

The program does not know which sampling plan you need. Take it from your quality agreement, your customer or the standard that applies to you, for example ISO 2859-1 for inspection by attributes, and enter it. No plan is built in.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8055 and enter the setup code printed in the terminal. Then add a sampling plan, a material with its tests, and a supplier. You need at least two users, because nobody can decide on their own samples.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8055` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Today | `/dashboard` | Viewer |
| Lots | `/lots` | Viewer |
| Sampling jobs | `/jobs` | Viewer |
| Workload | `/workload` | Viewer |
| Retained samples | `/retains` | Viewer |
| Materials | `/materials` | Viewer |
| Suppliers | `/suppliers` | Viewer |
| Sampling plans | `/plans` | Viewer |
| Reports | `/reports` | Viewer |
| Settings | `/settings` | Quality manager |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see everything except the settings, print labels, export |
| Sampler | also announce and receive deliveries, sample, enter certificates and results, remove retained samples after their time |
| Quality manager | also decide, void results, order retests, and maintain plans, materials, suppliers and settings |
| Administrator | also users, API tokens, audit trail, backup |

## API

Create a token under API tokens. A viewer token can read, an operator token can also write.

    TOKEN=...
    BASE=http://127.0.0.1:8055/api/v1

    # may production use this lot today?
    curl $BASE/lots/RM-000001 -H "Authorization: Bearer $TOKEN"
    {"lot":"RM-000001","material":"LACT",...,"state":"released","usable":true,"reason":"Released.",...}

    # announce a delivery
    curl -X POST $BASE/deliveries -H "Authorization: Bearer $TOKEN" \
      -d '{"material":"LACT","supplier":"MILK","order":"PO-103","quantity":75,"containers":3,"expected":"2026-12-24"}'

    # what is open, and one sample with its tests
    curl $BASE/samples -H "Authorization: Bearer $TOKEN"
    curl $BASE/samples/SP-000003 -H "Authorization: Bearer $TOKEN"

    # results from an instrument: container 0 is the composite; "value" for numbers, "pass" for pass or fail
    curl -X POST $BASE/samples/SP-000003/results -H "Authorization: Bearer $TOKEN" \
      -d '{"instrument":"KF-1","results":[{"test":"Water","container":0,"value":5.1},{"test":"Identity","container":2,"pass":true}]}'

All results of one call are saved, or none. A production system must use a lot only when it receives status 200 and `"usable":true`.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/lots/{number}` | Viewer |
| POST | `/api/v1/deliveries` | Sampler |
| GET | `/api/v1/samples` | Viewer |
| GET | `/api/v1/samples/{number}` | Viewer |
| POST | `/api/v1/samples/{number}/results` | Sampler |
<!-- /endpoints -->

## Limits

- No stock keeping. The program knows how many containers arrived, not how many are left.
- One value per test and container. There are no repeated determinations, no calculation from raw readings and no out-of-specification workflow with retests by a second analyst.
- The acceptance numbers of a table apply to tests that you mark as counted. There is no switching between normal, tightened and reduced inspection as in ISO 2859-1.
- The program is not validated for regulated production, and a decision is not an electronic signature with a second password.
- Certificates are entered by hand. Files cannot be attached.
- No email messages.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
