# shellcheck disable=SC2148
# shellcheck disable=SC2329

# Tests for ConsumableShares GPU sharing mode.
# Requires feature gate: ConsumableShares=true.

setup_file() {
  load 'helpers.sh'
  _common_setup
  local _iargs=("--set" "logVerbosity=6"
    "--set" "featureGates.MPSSupport=true"
    "--set" "featureGates.ConsumableShares=true"
    "--set" "consumableShares=4")
  if [ "${DISABLE_COMPUTE_DOMAINS:-}" = "true" ]; then
    _iargs+=("--set" "resources.computeDomains.enabled=false")
  fi
  iupgrade_wait "${TEST_CHART_REPO}" "${TEST_CHART_VERSION}" _iargs
}

setup() {
  load 'helpers.sh'
  _common_setup
  log_objects
}

bats::on_failure() {
  echo -e "\n\nFAILURE HOOK START"
  log_objects
  show_kubelet_plugin_error_logs
  show_gpu_plugin_log_tails
  echo -e "FAILURE HOOK END\n\n"
}

# bats test_tags=fastfeedback,gpu-sharing,consumable-shares
@test "GPUs: ConsumableShares — memory mode with 2 independent pods" {
  local _specpath="tests/bats/specs/gpu-consumable-shares-memory.yaml"

  kubectl apply -f "${_specpath}"
  kubectl wait --for=condition=READY pods "pod-share-memory-0" --timeout=45s
  kubectl wait --for=condition=READY pods "pod-share-memory-1" --timeout=45s

  run kubectl logs "pod-share-memory-0" -c ctr
  assert_output --partial "UUID: GPU-"
  local uid0="${output}"

  run kubectl logs "pod-share-memory-1" -c ctr
  assert_output --partial "UUID: GPU-"
  local uid1="${output}"

  assert_equal "$uid0" "$uid1"

  kubectl delete -f "${_specpath}"
  kubectl wait --for=delete pods "pod-share-memory-0" --timeout=30s
  kubectl wait --for=delete pods "pod-share-memory-1" --timeout=30s
}

# bats test_tags=fastfeedback,gpu-sharing,consumable-shares
@test "GPUs: ConsumableShares — integer shares mode with 2 independent pods" {
  local _specpath="tests/bats/specs/gpu-consumable-shares-integer.yaml"

  kubectl apply -f "${_specpath}"
  kubectl wait --for=condition=READY pods "pod-share-integer-0" --timeout=45s
  kubectl wait --for=condition=READY pods "pod-share-integer-1" --timeout=45s

  run kubectl logs "pod-share-integer-0" -c ctr
  assert_output --partial "UUID: GPU-"
  local uid0="${output}"

  run kubectl logs "pod-share-integer-1" -c ctr
  assert_output --partial "UUID: GPU-"
  local uid1="${output}"

  assert_equal "$uid0" "$uid1"

  kubectl delete -f "${_specpath}"
  kubectl wait --for=delete pods "pod-share-integer-0" --timeout=30s
  kubectl wait --for=delete pods "pod-share-integer-1" --timeout=30s
}

# bats test_tags=fastfeedback,gpu-sharing,consumable-shares
@test "GPUs: ConsumableShares — MPS request fails when consumable shares enabled" {
  local _specpath="tests/bats/specs/gpu-mps.yaml"

  kubectl apply -f "${_specpath}"
  # Pod should fail to reach READY because driver rejects MPS under consumable shares
  run kubectl wait --for=condition=READY pods "pod-mps" --timeout=15s
  [ "$status" -ne 0 ]

  kubectl delete --ignore-not-found -f "${_specpath}"
}

# bats test_tags=fastfeedback,gpu-sharing,consumable-shares
@test "GPUs: ConsumableShares — non-memory capacities are pinned to a zero request" {
  # Count capacities other than memory and shares that lack a zero-only
  # requestPolicy, and the capacities that do have one. Quantities are
  # serialized as strings in the ResourceSlice JSON.
  local _jq='[.items[] | select(.spec.driver == "gpu.nvidia.com") | .spec.devices[].capacity // {}
    | to_entries[] | select(.key != "memory" and .key != "shares")]'
  run bash -c "kubectl get resourceslices -o json | jq '${_jq} | length'"
  assert_success
  [ "${output}" -gt 0 ]

  run bash -c "kubectl get resourceslices -o json | jq '${_jq}
    | map(select(.value.requestPolicy.default != \"0\" or .value.requestPolicy.validValues != [\"0\"])) | length'"
  assert_success
  assert_output "0"
}

# bats test_tags=fastfeedback,gpu-sharing,consumable-shares
@test "GPUs: ConsumableShares — multiprocessors request is not allocated" {
  local _specpath="tests/bats/specs/gpu-consumable-shares-sm-request.yaml"

  kubectl apply -f "${_specpath}"
  # A non-zero amount of a pinned capacity is invalid, so the claim must not allocate.
  run kubectl wait --for=condition=READY pods "pod-share-sm-request" --timeout=15s
  [ "$status" -ne 0 ]

  run kubectl get resourceclaim "claim-share-sm-request" -o jsonpath='{.status.allocation}'
  assert_success
  assert_output ""

  kubectl delete --ignore-not-found -f "${_specpath}"
}
