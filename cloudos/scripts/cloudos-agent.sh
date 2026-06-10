#!/usr/bin/env bash
set -euo pipefail

CONFIG_PATH="${CONFIG_PATH:-/etc/tci/cloudos-agent.json}"
POLL_INTERVAL="${POLL_INTERVAL:-5}"
DRY_RUN="${DRY_RUN:-1}"

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "required command not found: $1" >&2
    exit 2
  fi
}

json_value() {
  jq -r "$1 // empty" "$CONFIG_PATH"
}

api_get() {
  curl -fsS -H "Authorization: Bearer $TERMINAL_TOKEN" "$SERVER_URL$1"
}

api_post() {
  local path="$1"
  local body="$2"
  curl -fsS -X POST \
    -H "Authorization: Bearer $TERMINAL_TOKEN" \
    -H "Content-Type: application/json" \
    --data "$body" \
    "$SERVER_URL$path" >/dev/null
}

report_progress() {
  local task_id="$1"
  local status="$2"
  local progress="$3"
  local stage="$4"
  local message="${5:-}"
  local body
  body="$(jq -nc \
    --arg status "$status" \
    --arg stage "$stage" \
    --arg message "$message" \
    --argjson progress "$progress" \
    '{status:$status, progress:$progress, stage:$stage, message:$message}')"
  api_post "/api/agent/tasks/$task_id/progress" "$body"
}

heartbeat() {
  local ip
  ip="$(hostname -I 2>/dev/null | awk '{print $1}')"
  local body
  body="$(jq -nc --arg ip "$ip" '{status:"online_cloudos", ip:$ip, current_system:"cloudos"}')"
  api_post "/api/agent/heartbeat" "$body"
}

payload_value() {
  local payload_json="$1"
  local filter="$2"
  jq -r "$filter // empty" <<<"$payload_json"
}

run_predownload_image() {
  local task_id="$1"
  local payload_json="$2"
  local image_version_id sha256
  image_version_id="$(payload_value "$payload_json" '.image_version_id')"
  sha256="$(payload_value "$payload_json" '.sha256')"
  if [[ -z "$image_version_id" ]]; then
    report_progress "$task_id" "failed" 0 "validating" "image_version_id is required"
    return
  fi

  report_progress "$task_id" "running" 10 "downloading" "downloading image $image_version_id"
  IMAGE_VERSION_ID="$image_version_id" SERVER_URL="$SERVER_URL" TERMINAL_TOKEN="$TERMINAL_TOKEN" CACHE_DIR="$CACHE_DIR" SHA256="$sha256" \
    "$(dirname "$0")/download-image.sh"
  report_progress "$task_id" "succeeded" 100 "completed" "image $image_version_id cached"
}

run_restore_system() {
  local task_id="$1"
  local payload_json="$2"
  local image_version_id sha256 image_path
  image_version_id="$(payload_value "$payload_json" '.image_version_id')"
  sha256="$(payload_value "$payload_json" '.sha256')"
  if [[ -z "$image_version_id" ]]; then
    report_progress "$task_id" "failed" 0 "validating" "image_version_id is required"
    return
  fi

  report_progress "$task_id" "running" 15 "downloading" "downloading image $image_version_id"
  image_path="$(IMAGE_VERSION_ID="$image_version_id" SERVER_URL="$SERVER_URL" TERMINAL_TOKEN="$TERMINAL_TOKEN" CACHE_DIR="$CACHE_DIR" SHA256="$sha256" \
    "$(dirname "$0")/download-image.sh")"
  report_progress "$task_id" "running" 45 "verifying" "image verified"
  IMAGE_PATH="$image_path" TARGET_PARTITION="$RUNTIME_PARTITION" EFI_PARTITION="$EFI_PARTITION" DRY_RUN="$DRY_RUN" \
    "$(dirname "$0")/materialize-windows10-uefi.sh"
  report_progress "$task_id" "succeeded" 100 "rebooting" "restore flow completed"
}

run_enter_cloudos() {
  local task_id="$1"
  report_progress "$task_id" "running" 50 "setting_next_boot" "cloudos is already active"
  report_progress "$task_id" "succeeded" 100 "entering_cloudos" "cloudos active"
}

handle_task() {
  local task_json="$1"
  local task_id task_type payload_json
  task_id="$(jq -r '.id' <<<"$task_json")"
  task_type="$(jq -r '.type' <<<"$task_json")"
  payload_json="$(jq -r '.payload_json // "{}"' <<<"$task_json")"

  case "$task_type" in
    predownload_image)
      run_predownload_image "$task_id" "$payload_json"
      ;;
    restore_system|apply_system_template)
      run_restore_system "$task_id" "$payload_json"
      ;;
    enter_cloudos)
      run_enter_cloudos "$task_id"
      ;;
    *)
      report_progress "$task_id" "failed" 0 "unsupported" "unsupported cloudos task: $task_type"
      ;;
  esac
}

poll_tasks() {
  api_get "/api/agent/tasks" | jq -c '.[]' | while read -r task; do
    handle_task "$task"
  done
}

main() {
  require_command curl
  require_command jq
  if [[ ! -f "$CONFIG_PATH" ]]; then
    echo "config not found: $CONFIG_PATH" >&2
    exit 2
  fi

  SERVER_URL="$(json_value '.server_url')"
  TERMINAL_TOKEN="$(json_value '.terminal_token')"
  CACHE_DIR="$(json_value '.cache_dir')"
  LOG_DIR="$(json_value '.log_dir')"
  RUNTIME_PARTITION="$(json_value '.runtime_partition')"
  EFI_PARTITION="$(json_value '.efi_partition')"

  if [[ -z "$SERVER_URL" || -z "$TERMINAL_TOKEN" || -z "$CACHE_DIR" || -z "$LOG_DIR" ]]; then
    echo "server_url, terminal_token, cache_dir, and log_dir are required in $CONFIG_PATH" >&2
    exit 2
  fi

  mkdir -p "$CACHE_DIR" "$LOG_DIR"
  while true; do
    heartbeat || true
    poll_tasks || true
    sleep "$POLL_INTERVAL"
  done
}

main "$@"
