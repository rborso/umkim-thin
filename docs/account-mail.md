# Configure and test outbound email

The admin console can configure and test a generic SMTP submission server. The
configuration is write-only and stored in the `umkim-thin-smtp` Secret. Email is
off by default. **This does not enable password recovery, verify recovery
addresses, configure app mail, or create mailboxes.** Password resets remain
manual through LLDAP; the console's emergency credential is separate. See the
[account recovery plan](account-recovery-plan.md) for the remaining work.

## Choose a sender

Use a dedicated account or sender credential. Your SMTP provider must support
authenticated SMTP submission with `AUTH PLAIN` over TLS. Use one of:

| Transport | Address example |
|---|---|
| STARTTLS, normally TCP 587 | `submission://smtp.gmail.com:587` |
| Implicit TLS, normally TCP 465 | `submissions://smtp.example.net:465` |

Use the sender address the provider authorizes. For Gmail this is typically the
Gmail address; use an app password if Google allows it for the account. For
Zoho, use the hostname shown in your account for your plan and datacenter. A
provider that only supports OAuth or requires plaintext SMTP is not supported
by this check. The certificate must be valid for the configured hostname and
trusted by the system. Neither inbound port 25 nor a change to your MX or DynDNS
is needed. The test pod needs DNS and outbound access to the SMTP port.

## Set up the console

## Configure in the console (recommended)

Open the admin console's **Email** tab and fill in:

| Field | Value |
|---|---|
| SMTP URL | `submission://smtp.gmail.com:587` (STARTTLS) or `submissions://smtp.example.net:465` (implicit TLS) |
| From | the sender the provider authorizes |
| Username / Password | the SMTP submission credential |
| Test recipient | the one mailbox the test may send to |

**Save SMTP** writes the `umkim-thin-smtp` Secret. The credentials are
**write-only**: the console never returns or displays them. Re-enter them to
change the configuration. **Send test email** sends one message to the stored
recipient; **Remove configuration** deletes the Secret.

The console reads the Secret directly, so there is no projection delay for the
status or the test. The recovery front and other workloads read the **projected
Secret** and may take a few seconds to catch up.

## Alternative: create the Secret directly

For automation or an air-gapped setup, write the same Secret with an authorized
kubeconfig. Use the Zoho hostname that worked in your SMTP test. The password
prompt accepts the Zoho app password, or the normal mailbox password if your
account permits it:

```bash
(
  set -euo pipefail
  umask 077
  cfg=$(mktemp)
  trap 'rm -f -- "$cfg"' EXIT

  python3 - "$cfg" <<'PY'
import getpass
import json
import sys

with open("/dev/tty") as terminal:
    def ask(prompt):
        sys.stderr.write(prompt)
        sys.stderr.flush()
        answer = terminal.readline()
        if not answer:
            raise SystemExit("setup cancelled")
        return answer.strip()

    settings = {
        "address": ask("SMTP URL (submission://HOST:587 or submissions://HOST:465): "),
        "from": ask("From address: "),
        "username": ask("SMTP username: "),
        "password": getpass.getpass("SMTP password: "),
        "testRecipient": ask("Test recipient: "),
    }

with open(sys.argv[1], "w") as f:
    json.dump(settings, f)
PY

  kubectl -n umkim-thin create secret generic umkim-thin-smtp \
    --from-file=smtp.json="$cfg" --dry-run=client -o yaml |
    kubectl -n umkim-thin apply --server-side -f -
)
```

After writing the Secret directly, open **Email** to confirm the sender and
recipient, then click **Send test email**. The console reads the Secret, so no
projection wait is needed for the check. It never displays the credentials or
accepts an arbitrary recipient. It reports whether the provider accepted the
message; check the recipient's inbox or spam folder.

The CLI can use the same mounted configuration inside the console pod:

```bash
kubectl -n umkim-thin exec deploy/umkim-thin-console -c console -- \
  umkim-thin account-mail test
```

To disable console email, use **Remove configuration** in the console (or
delete `umkim-thin-smtp` after confirming no other workload uses it). To rotate
credentials, save the configuration again with the new username/password, or
rerun the Secret recipe. Helm and the installer don't create or replace this
Secret. Platform backups can include it; protect those archives accordingly.

## Configure Nextcloud notifications separately

This works without a Nextcloud chart upgrade. In Nextcloud, sign in as an admin
and go to **Settings → Administration → Basic settings → Email server**:

1. Choose **SMTP** and enter the same Zoho hostname. Use **SSL/TLS on 465**, or
   **None/STARTTLS on 587** if that is the port you tested.
2. Set **Authentication required** and enter the sender's full mailbox address
   and its password. Use a separate Nextcloud app password if Zoho offers app
   passwords for the account. The From address must be authorized by Zoho;
   enter the local part and domain separately if the form splits them.
3. Set the Nextcloud administrator's **personal email** to your test inbox.
   Click **Send email** and confirm arrival. This tests the Nextcloud pod's own
   network path and settings, regardless of the console's SMTP configuration.

Nextcloud stores its own configuration on its persistent volume. A normal
platform upgrade doesn't reinstall Nextcloud, overwrite these settings, or
copy the console's credentials into it. If you also want Nextcloud's own
local-account resets to stay manual, set its `lost_password_link` system
setting to `disabled` before enabling mail. This is separate from LLDAP
password resets. Treat any backup of the Nextcloud configuration as sensitive.

## Test on an older platform with a one-shot Job

Create a Secret from two private files; don't put a password in Helm values,
shell arguments, or the Git repository. The files should contain only the
username and password respectively. Run this from an authorized workstation:

```bash
kubectl -n identity create secret generic account-mail-smtp \
  --from-file=username=/secure/path/smtp-username \
  --from-file=password=/secure/path/smtp-password
```

Save a values file containing **only non-secret settings**. The image must be
built from a revision that contains the `account-mail` command. For a locally
imported image, use its exact containerd tag and, if only one node has it, add a
`nodeSelector` for that node. Use an operator-controlled test recipient:

```yaml
enabled: true
image:
  ref: localhost/umkim-thin:novice # Example; use the tag you built/imported
  pullPolicy: Never              # For a locally imported image only
smtp:
  address: submission://smtp.gmail.com:587
  from: sender@gmail.com
  existingSecret:
    name: account-mail-smtp
testRecipient: operator@example.net
```

```bash
helm template account-mail charts/account-mail -n identity -f mail-check.yml |
  kubectl -n identity create -f -
kubectl -n identity wait --for=condition=complete job/account-mail-smtp --timeout=120s
kubectl -n identity logs job/account-mail-smtp
```

SMTP acceptance is not proof of inbox delivery; check the recipient's inbox or
spam folder. If the Job fails, its logs report a stage such as TLS, authentication
or recipient rejection without printing provider responses or credentials. If
the container never starts, inspect Job events for image or Secret mount errors.

Delete the Job before repeating the test. Delete the dedicated Secret when
you no longer need it. Platform backups can contain cluster Secrets; protect
those archives and rotate or revoke the SMTP credential if an archive is exposed.

```bash
kubectl -n identity delete job account-mail-smtp
kubectl -n identity delete secret account-mail-smtp
```

## Run locally instead

This checks SMTP from your workstation, not from the cluster. From a source
checkout, use the same private credential files:

```bash
UMKIM_THIN_SMTP_ADDRESS=submission://smtp.gmail.com:587 \
UMKIM_THIN_SMTP_FROM=sender@gmail.com \
UMKIM_THIN_SMTP_USERNAME_FILE=/secure/path/smtp-username \
UMKIM_THIN_SMTP_PASSWORD_FILE=/secure/path/smtp-password \
  go run ./cmd/umkim-thin account-mail test --to operator@example.net
```
