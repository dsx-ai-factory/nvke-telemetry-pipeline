#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

# Fails when a source file lacks the NVIDIA SPDX header, when any file declares
# a license other than Apache-2.0, or when a chart's LICENSE copy differs from
# the root LICENSE.
#
# Headers are required on Go, shell, Helm helpers, the Tiltfile, workflows and
# every other YAML file outside .github/ and the docs directories, except the
# NVCB golden outputs that `go test ./... -update` regenerates. Helm templates
# carry the header in a template comment, so it is not rendered. Docs and their
# examples, dashboards and GitHub configuration other than workflows are not
# checked.

set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

status=0

copyright='SPDX-FileCopyrightText: Copyright \(c\) [0-9]{4}(-[0-9]{4})? NVIDIA CORPORATION & AFFILIATES\. All rights reserved\.'
license='SPDX-License-Identifier: Apache-2\.0'

while IFS= read -r -d '' file; do
  head="$(head -n 5 -- "${file}")"
  if ! grep -Eq "${copyright}" <<<"${head}" || ! grep -Eq "${license}" <<<"${head}"; then
    echo "::error file=${file}::missing the SPDX header in its first five lines"
    status=1
  fi
done < <(
  git ls-files -z -- \
    '*.go' '*.sh' '*.tpl' '*.yaml' '*.yml' '*Tiltfile' \
    ':(exclude).github/*.yaml' ':(exclude).github/*.yml' \
    ':(exclude)docs/*.yaml' ':(exclude)docs/*.yml' \
    ':(exclude)nvcb/docs/*.yaml' ':(exclude)nvcb/docs/*.yml' \
    ':(exclude)nvcb/tests/pass/*/output.yaml'
  git ls-files -z -- '.github/workflows/*.yaml' '.github/workflows/*.yml'
)

while IFS= read -r match; do
  echo "::error file=${match%%:*}::declares a license other than Apache-2.0: ${match#*:*:}"
  status=1
done < <(git grep -n -E 'SPDX-License-Identifier:' -- ':!.github/scripts/check-license-headers.sh' \
  | grep -Ev 'SPDX-License-Identifier: Apache-2\.0[[:space:]]*(\*/\}\}|-->)?[[:space:]]*$' || true)

for copy in nktp/LICENSE nvcb/chart/LICENSE; do
  if ! cmp -s LICENSE "${copy}"; then
    echo "::error file=${copy}::differs from the root LICENSE"
    status=1
  fi
done

if [[ "${status}" -ne 0 ]]; then
  echo "Copy the header from any file of the same type, for example .github/workflows/secret-scan.yaml, or nktp/templates/watchdog.yaml for a Helm template."
fi
exit "${status}"
