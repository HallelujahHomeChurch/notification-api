#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

cat >"$tmp_dir/az" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail

vault="/subscriptions/test/resourceGroups/alive/providers/Microsoft.KeyVault/vaults/alive-notification-test"
role="/subscriptions/test/providers/Microsoft.Authorization/roleDefinitions/4633458b-17de-408a-b874-0445c86b69e6"
case "$1 $2" in
  "account show")
    echo test
    ;;
  "keyvault show")
    jq -nc --arg id "$vault" '{
      id:$id,
      properties:{
        enableRbacAuthorization:true,
        enablePurgeProtection:true,
        publicNetworkAccess:"Enabled",
        accessPolicies:[],
        networkAcls:{
          bypass:"AzureServices",
          defaultAction:"Deny",
          ipRules:[],
          virtualNetworkRules:[{
            id:"/subscriptions/test/resourceGroups/alive/providers/Microsoft.Network/virtualNetworks/alive-vnet/subnets/aca"
          }]
        }
      }
    }'
    ;;
  "network vnet")
    echo "/subscriptions/test/resourceGroups/alive/providers/Microsoft.Network/virtualNetworks/alive-vnet/subnets/aca"
    ;;
  "identity show")
    case "$*" in
      *notification-api-identity*) echo api ;;
      *notification-worker-identity*) echo worker ;;
      *notification-migrate-identity*) echo migrate ;;
    esac
    ;;
  "resource show")
    if [[ "$*" == *notification-worker-eligibility-token* && "$*" == *properties.secretUriWithVersion* ]]; then
      echo "https://alive-notification-test.vault.azure.net/secrets/notification-worker-eligibility-token/${MOCK_WORKER_SECRET_VERSION:-missing}"
      exit 0
    fi
    for secret in notification-account-private-token notification-engagement-send-token notification-operations-send-token; do
      if [[ "$*" == *"$secret"* && "$*" == *properties.secretUriWithVersion* ]]; then
        echo "https://alive-notification-test.vault.azure.net/secrets/$secret/${MOCK_WRITE_SECRET_VERSION:-missing}"
        exit 0
      fi
    done
    if [[ "$*" == *notification-engagement-status-token* ]]; then
      case "${MOCK_STATUS_SECRET:-absent}" in
        absent) exit 3 ;;
        disabled) echo false; exit ;;
      esac
    fi
    echo true
    ;;
  "role assignment")
    principal=""
    while (($#)); do
      if [[ "$1" == "--assignee-object-id" ]]; then
        principal="$2"
        break
      fi
      shift
    done
    secrets=()
    case "$principal" in
      api)
        secrets=(notification-database-url notification-data-encryption-key notification-hash-key notification-encryption-keys-json notification-hash-keys-json)
        if [[ "${MOCK_WRITE_ROLE:-false}" == true ]]; then
          secrets+=(notification-account-private-token notification-engagement-send-token)
        fi
        if [[ "${MOCK_BOOKING_ROLE:-false}" == true ]]; then secrets+=(notification-operations-send-token); fi
        if [[ "${MOCK_STATUS_ROLE:-false}" == true ]]; then
          secrets+=(notification-engagement-status-token)
        fi
        ;;
      worker)
		secrets=(notification-database-url notification-data-encryption-key notification-encryption-keys-json notification-vapid-private-key)
        if [[ "${MOCK_RETIRED_SMTP_ROLES:-false}" == true ]]; then
          secrets+=(notification-smtp-username notification-smtp-password)
        fi
        if [[ "${MOCK_WORKER_ROLE:-false}" == true ]]; then
          secrets+=(notification-worker-eligibility-token)
        fi
        ;;
      migrate)
        secrets=(notification-database-url notification-migrate-database-url)
        ;;
    esac
    jq -nc --arg vault "$vault" --arg role "$role" --argjson extra "${MOCK_EXTRA_ROLE:-false}" \
      --args '
        [$ARGS.positional[] | {
          scope:($vault + "/secrets/" + .),
          roleDefinitionId:$role
        }]
        + if $extra and ($ARGS.positional | length) > 1 then [{
            scope:($vault + "/secrets/" + $ARGS.positional[0]),
            roleDefinitionId:"/subscriptions/test/providers/Microsoft.Authorization/roleDefinitions/admin"
          }] else [] end
      ' "${secrets[@]}"
    ;;
esac
MOCK
chmod +x "$tmp_dir/az"

PATH="$tmp_dir:$PATH" RESOURCE_GROUP=alive NOTIFICATION_VAULT_NAME=alive-notification-test \
  "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
if PATH="$tmp_dir:$PATH" MOCK_EXTRA_ROLE=true RESOURCE_GROUP=alive \
  NOTIFICATION_VAULT_NAME=alive-notification-test \
  "$repo_root/scripts/verify-secret-scope.sh" >/dev/null 2>&1; then
  echo "secret preflight accepted an extra secret role" >&2
  exit 1
fi

PATH="$tmp_dir:$PATH" MOCK_STATUS_SECRET=enabled MOCK_STATUS_ROLE=true RESOURCE_GROUP=alive \
  NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
for state in absent disabled; do
  if PATH="$tmp_dir:$PATH" MOCK_STATUS_SECRET="$state" MOCK_STATUS_ROLE=true RESOURCE_GROUP=alive \
    NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null 2>&1; then
    echo "secret preflight accepted a status grant without an enabled secret" >&2
    exit 1
  fi
done

version=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
PATH="$tmp_dir:$PATH" MOCK_WORKER_SECRET_VERSION="$version" MOCK_WORKER_ROLE=true \
  NOTIFICATION_WORKER_ELIGIBILITY_SECRET_VERSION="$version" RESOURCE_GROUP=alive \
  NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
if PATH="$tmp_dir:$PATH" MOCK_WORKER_SECRET_VERSION=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb MOCK_WORKER_ROLE=true \
  NOTIFICATION_WORKER_ELIGIBILITY_SECRET_VERSION="$version" RESOURCE_GROUP=alive \
  NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null 2>&1; then
  echo "secret preflight accepted a different worker credential version" >&2
  exit 1
fi

PATH="$tmp_dir:$PATH" MOCK_WRITE_SECRET_VERSION="$version" MOCK_WRITE_ROLE=true \
  NOTIFICATION_ACCOUNT_PRIVATE_SECRET_VERSION="$version" NOTIFICATION_ENGAGEMENT_SEND_SECRET_VERSION="$version" \
  RESOURCE_GROUP=alive NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
if PATH="$tmp_dir:$PATH" MOCK_WRITE_SECRET_VERSION="$version" MOCK_WRITE_ROLE=false \
  NOTIFICATION_ACCOUNT_PRIVATE_SECRET_VERSION="$version" NOTIFICATION_ENGAGEMENT_SEND_SECRET_VERSION="$version" \
  RESOURCE_GROUP=alive NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null 2>&1; then
  echo "secret preflight accepted private writes without scoped reader roles" >&2
  exit 1
fi
PATH="$tmp_dir:$PATH" MOCK_WRITE_SECRET_VERSION="$version" MOCK_BOOKING_ROLE=true \
  NOTIFICATION_OPERATIONS_SEND_SECRET_VERSION="$version" RESOURCE_GROUP=alive NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
if PATH="$tmp_dir:$PATH" MOCK_WRITE_SECRET_VERSION="$version" MOCK_BOOKING_ROLE=false \
  NOTIFICATION_OPERATIONS_SEND_SECRET_VERSION="$version" RESOURCE_GROUP=alive NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null 2>&1; then
  echo "secret preflight accepted booking admission without its scoped role" >&2
  exit 1
fi
PATH="$tmp_dir:$PATH" MOCK_RETIRED_SMTP_ROLES=true RESOURCE_GROUP=alive \
  NOTIFICATION_VAULT_NAME=alive-notification-test "$repo_root/scripts/verify-secret-scope.sh" >/dev/null
echo "secret scope self-test passed"
