# Clinic workflows and local verification

## Local services

The web portal uses port 3002 and forwards requests to the Go API on port 8080. Check that DATABASE_URL targets the loopback database vetapp_local before starting the API with migrations enabled. Use a separate disposable database for TEST_DATABASE_URL. The integration harness resets fixtures.

Migrations 038–056 cover procedure metadata, templates, catalog settings, billed lines, team profiles, operational settings, booking branches, uploaded credentials, stock batches, expenses, branch activity, visit start and completion, branch receipts, collected payments, per-user branch permissions, booking length, joint visits, fractional stock usage and clinic access. Run them through the migration runner. Deploy the API schema before enabling the corresponding portal features.

## Clinic sign-in and account approval

1. Choose a language on the sign-in page. The eye button toggles password visibility. Remembering sign-in details stores the identifier on that browser and offers the password to the browser password manager where supported. Leave this off on shared workstations.
2. A clinic applicant enters the clinic name, contact, address, email, mobile and a password. A separate consent checkbox is required. No clinic account exists until a VetApp administrator opens Clinic applications, verifies the contact and approves the request. The applicant can then use that password in the web portal. The first successful portal sign-in populates the legacy password field. Rejection clears the pending hash. Registration uses a generic acknowledgement to avoid disclosing existing accounts.
3. Five incorrect passwords lock the email for 15 minutes. A successful password check clears the failure count. A 15-minute gap also clears it. Login with a personal ID uses the associated email failure budget. If several accounts share an ID, an incorrect password counts against each candidate. A locked account cannot use a device PIN to bypass the lock. Branch network rules remain independent.
4. Clinic recovery requires the registered email and mobile together, followed by a six-digit SMS code and then a different email challenge. Each challenge is valid for ten minutes with up to five attempts. A successful reset clears the account lock, revokes sessions and removes its quick-login PIN. Phone-only reset is for pet owners. Tests capture messages locally using fakes. The local demo has external delivery disabled.
5. Change dashboard zoom from the header. The browser keeps the chosen level between visits. The default is 100%.

The whole sign-in notice opens the localized personal-data policy in a new tab. A separate user agreement URL has not been supplied. The password field shows Caps Lock status and the script of the last letter typed while focused. Browsers do not reliably expose the system keyboard layout.

Email and quick PIN sign-in use the authenticated account’s hospital. If several branches are available, choose one after verifying the password or PIN. New tabs inherit the most recent selection for this login. Existing tabs keep their own branch to protect open visits. One accessible location opens directly. Accounts without a branch setup retain hospital access. The API rechecks branch assignments and IP rules on selection and records the selected location at sign-in. The dashboard branch menu remains available for later changes.

The separate consent checkbox records the time of submission. No legal sign-off is implied.

## What changed

| Earlier workflow | Current workflow |
| --- | --- |
| Additional owner numbers collapsed | The primary number is still the registration number. Other contact numbers are visible on the card. |
| Patient actions included booking in the header | Form 100 opens a printable draft alongside the border certificate. Booking is in the appointments tab. |
| Long procedure lists | Choose compact or detailed visit history. Select a linked chip or sterilization date to open that procedure. Re-chipping starts a new record. Editing an older implant preserves the current one. Removing the current implant restores the preceding record unless the card was changed manually. |
| Generic preventive-care entry | Use the vaccination, deworming or ectoparasite tab. Shortcuts count from today. The date remains editable. Drug expiry is checked against the procedure date. New canine and feline vaccinations require a recognized type and a product. The API also requires the serial number and return date. Older incomplete records can receive unrelated corrections. |
| Manual transcription | Save a diagnosis, procedure, laboratory or test template. Use + next to a note to append just that field. The main visit picker appends all three notes. Use the species filter and shared or private visibility. A clinic owner can manage every clinic template. |
| Lab results in free text | Start with a template or file. A numeric range marks low and high results with arrows. The report is stored as text, so the saved result preserves the range and flag. Reprint a saved report from the expanded history entry. Older free text stays visible if the columns cannot be recovered. Reference ranges must be supplied by the clinic. |
| One price list | Separate tabs cover services, medicines and supplies. Use exported column order for CSV or XLSX. Re-import matches by category and exact name. Ambiguous matches are rejected. Assignments and branch selections stay on existing items. |
| Manual medicine charges | Select catalog lines and quantity. Excluding a line keeps it visible and removes its charge. The first saved procedure carries the billable lines. Direct price corrections are blocked. During recovery of an open visit the item list can be corrected. The server checks its previous contents, base price and payment state before recalculating the total. |
| Stock quantity and price | Each stock row can carry a serial number and expiry. An exact product match with one stocked batch can prefill these values. Select the correct batch when several exist. Enable clinical use by choosing a stock unit. See the allocation rules below. |
| Basic staff accounts | Owners in unlocked admin mode manage profiles, service assignments, shifts, leave, compensation and operations. Vets can update their own profile once created. The profile and each diploma have separate visibility switches. |
| Calendar without shift checks | The header switches locations within one hospital. The API checks branch membership, IP policy, procedure eligibility, leave, working hours and occupied slots. Earlier bookings with no location remain visible at every location. |
| Every location used the same permissions | The owner can assign a vet or administrator role per location and override bookings, procedure edits, payments, sales, stock management and expenses. |
| Empty reminders and expenses pages | Reminders list follow-ups by due date and link to patient cards. Expenses support entry, removal and date totals. No SMS is sent from either page. |
| Hospital records could appear on another hospital’s certificate or allergy list | Staff see their hospital’s history across locations. The owner can use the app to see all treating hospitals and choose to share the history. |
| A follow-up needed a call | The owner can open a published specialist on an earlier visit, select a service, branch, day and time and confirm a return appointment. |

## Operational assumptions

- The payroll workbook prorates the monthly salary by active calendar days within each month. Enter the first and last working dates as appropriate. An inactive person with no last date receives no fixed pay. Current rates apply to the selected period. Check rates before re-exporting older months.
- Commission uses collected revenue on the recorded payment date. A discounted 100 GEL service paid at 80 GEL earns 8 GEL at 10%. The discount is shared proportionally across billed items. Medicines and supplies do not earn commission. Issued fiscal returns reverse commission in the return period. Older ordinary payments with no procedure links are flagged and excluded. Check the Notes sheet before paying staff.
- Reception marks arrivals under Booked visits. The assigned veterinarian uses Start visit on the appointment to stop its overdue alert. Opening a different appointment for that pet leaves the first one unchanged. A current or future booking allows the clinic to open the patient card. Other hospitals’ procedures remain private.
- Finish visit records completion and alerts checkout once for each unpaid visit. It does not collect money. The cashier opens the alert and confirms the actual payment. The doctor can collect directly if authorized. New payment records reference the procedures they settle, including split payments.
- Administrators select a stock custodian and notification recipients. With no selection the assigned doctor receives booking alerts and administrators receive checkout alerts. The portal checks every ten seconds and on return to the tab. Background throttling can delay delivery. Sound requires a user interaction.
- The audit log records successful sign-ins and estimates duration from the last observed request. The owner is exempt from IP rules. Session activity is kept for 90 days and alert events for one day. Confirm the retention period before deployment.
- Set VETAPP_TRUSTED_CLIENT_IP_HEADER on the portal only behind a trusted ingress that overwrites that single IP header and prevents direct access. Configure TRUSTED_PROXY_CIDRS on the API for the forwarding proxy. Verify the peer address in the audit log before using IP restrictions. Without forwarding the API sees its immediate peer.
- PDFs and images use the existing private storage and scanner configuration. Documents start private. Owner access requires an owned patient, a matching procedure and active published vet profile, and explicit document publication. Downloads use short-lived links.

## Branch setup

1. Sign in as the hospital owner and unlock admin mode. In Vets / Staff, edit a vet and add a shift for each location. Use the same branch spelling across profiles. The server assigns an ID to each location within the hospital and keeps one permission record per account and branch. Two hospitals can use the same location name. The portal sends both ID and name. Only the staff menu can recover from an outdated ID by requesting an allowed location. A failed payment or booking must never retry automatically in another branch. Editing the spelling creates a different location, so check existing schedules and historical reporting first.
2. Set a role for each location. A branch administrator can unlock that branch’s reports and manage prices exclusive to that branch. Shared price changes and staff management require hospital authority. Payroll and bank details remain owner-only. A hospital-wide administrator retains their existing authority unless assigned the vet role in the selected location.
3. Choose a branch in the header. The page reloads with the existing login. Visit drafts are stored separately by branch. Save other edits first. If the portal has no saved choice, the server can fall back to the first location allowed by IP policy. Staff without shifts retain the legacy hospital view. Only assign that access to people who need it.
4. Reports for a location include new procedures and payments tagged there. Hospital totals include older unassigned transactions. Unassigned pharmacy stock remains shared. The login journal records the location selected at sign-in. It does not track time in each subsequent location.
5. For online follow-ups, enable the vet’s public profile, set shifts and explicitly assign the vet to a priced service. The mobile app offers matching species and branch services over the next 90 days. It checks the full service duration against shifts and other bookings. The API checks price and availability again at confirmation. Use Reschedule on the calendar or patient appointments to move an existing booking or give it a time. The current booking does not block its own replacement slot. Select the location for older unassigned bookings.

## Visit details

- Enter both start and end, or leave both blank. If two vets attend, select the second vet under joint visits. The primary vet receives the commission.
- A deworming preset can use the clinic’s quantity per kilogram. Enter a verified patient weight. Missing or ambiguous weights and results needing more than three decimal places require manual review. A range price needs manual entry.
- When a non-fiscal payment differs from the selected total, the portal requests confirmation. Confirming settles every selected procedure. It does not leave a balance.
- To print lab work, open the specific report preview before printing. A saved current lab and a historical lab each have their own preview.
- The mobile app no longer offers account deletion in Settings. Old links go to Security. The backend account lifecycle remains available.

## Clinical stock

Existing items remain retail-only until a stock manager selects a clinical unit. Record the available balance in that unit, with up to three decimal places. The system does not convert a box into tablets or a vial into milliliters. Retail sales still use whole units.

When saving a preventive treatment, the product name, unit, serial and expiry must match one available clinical batch. Select the relevant lot before saving. A product with no clinical stock configured in the selected location or shared stock has no automatic deduction. Legacy multi-product treatments require manual reconciliation. Items entered as separate visit supplies count separately, so avoid entering the same dose twice.

General supplies can draw from multiple lots in expiry order. A line excluded from payment still consumes stock. If there is insufficient stock, the save rolls back. Editing a supply quantity changes only the difference and deleting an unpaid procedure restores recorded withdrawals. Older visits do not generate retrospective withdrawals.

## Payroll export

The owner can download the normal report or load a blank, single-sheet XLSX with headers in row one and map the columns locally. Include an identifier and the payable total. Check the exported amounts before using a bank or accounting system. This export does not transmit payments. A proprietary layout with extra rows, formulas or special formatting needs separate validation.

Deactivation defaults the employment end date to today when left empty. A settled procedure keeps its original vet. Payroll uses current rates and assigns commission to the primary vet only. These are implementation assumptions.

## Verification before release

Run [clinic-preflight.sql](../scripts/clinic-preflight.sql) with psql under an account that can read all team rows. Investigate any nonzero count before enabling employee login or transfer lookup. The script reads aggregate counts only.


Form 100 is an editable clinical summary. Employee sign-in is optional. Add a password and a branch schedule under Employees. The role defaults to booking access and can receive branch permissions for payments, sales, stock and expenses. Employee logins cannot edit medical records or be selected as a veterinarian. Deactivation revokes sessions and preserves history. Verify that the legacy integration reserves account group 5 for these accounts before release. The mobile booking entry point requires a previous procedure with that vet. Verify the bank import format, printed output, real private storage and file scanning, mobile device layout, and alert sound and delivery on clinic hardware.


### Same-day alerts and lab entry

An undismissed alert is available throughout the clinic day in Tbilisi. A started booking stops being overdue. Checkout alerts tied to procedures clear when paid. Dismissal is local to the tab.

On the patient laboratory page choose a preset or start a blank table. Add rows for indicators and columns for extra information. Keep the result and normal range in the second and third columns. Saved rapid tests remain laboratory records. The portal and owner app translate positive and negative values on display. Use clinic-approved ranges.
