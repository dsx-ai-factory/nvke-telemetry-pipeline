// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Creates and updates the repository's labels from .github/labels.yml.
// Without apply, only validates and logs what would change.

const fs = require('node:fs');
const path = require('node:path');

// GitHub label names are case-insensitive.
const key = (name) => name.toLowerCase();

function validate(labels) {
  if (!Array.isArray(labels)) return ['the file must be a list of labels'];

  const errors = [];
  const seen = new Set();
  labels.forEach((label, i) => {
    const { name, color, description } = label ?? {};
    if (typeof name !== 'string' || name.trim() === '') {
      errors.push(`entry ${i + 1}: name must be a non-empty string`);
      return;
    }
    if (seen.has(key(name))) errors.push(`${name}: listed more than once`);
    seen.add(key(name));
    if (typeof color !== 'string' || !/^[0-9a-f]{6}$/i.test(color)) {
      errors.push(`${name}: color must be six hex digits in quotes, without a #`);
    }
    if (typeof description !== 'string' || description.length > 100) {
      errors.push(`${name}: description must be a string of at most 100 characters`);
    }
  });
  return errors;
}

module.exports = async ({ github, context, core, apply }) => {
  const file = path.join(process.env.RUNNER_TEMP, 'labels.json');
  const labels = JSON.parse(fs.readFileSync(file, 'utf8'));

  const errors = validate(labels);
  if (errors.length > 0) {
    errors.forEach((error) => core.error(error, { file: '.github/labels.yml' }));
    core.setFailed(`.github/labels.yml has ${errors.length} error(s)`);
    return;
  }

  const existing = await github.paginate(github.rest.issues.listLabelsForRepo, {
    ...context.repo,
    per_page: 100,
  });
  const current = new Map(existing.map((label) => [key(label.name), label]));

  for (const { name, color, description } of labels) {
    const found = current.get(key(name));
    current.delete(key(name));

    if (!found) {
      core.info(`create ${name}`);
      if (apply) {
        await github.rest.issues.createLabel({ ...context.repo, name, color, description });
      }
    } else if (
      found.color.toLowerCase() !== color.toLowerCase() ||
      (found.description ?? '') !== description
    ) {
      core.info(`update ${found.name}: ${found.color} "${found.description ?? ''}" -> ${color} "${description}"`);
      if (apply) {
        await github.rest.issues.updateLabel({ ...context.repo, name: found.name, color, description });
      }
    }
  }

  for (const { name } of current.values()) core.info(`not listed, left alone: ${name}`);
  core.info(apply ? 'Labels match .github/labels.yml' : 'Dry run: nothing was changed');
};
