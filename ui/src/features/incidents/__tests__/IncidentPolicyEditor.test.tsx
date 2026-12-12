// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

import { IncidentPolicyScope } from '@/api/v1/schema';
import { IncidentPolicyEditor } from '../IncidentPolicyEditor';
import { policySetDraftFromAPI } from '../incidentDrafts';

describe('IncidentPolicyEditor', () => {
  it('shows inheritance as a routing mode without send-to controls', () => {
    const draft = policySetDraftFromAPI(
      {
        dagName: 'report',
        enabled: false,
        inheritParent: true,
        policies: [],
      },
      IncidentPolicyScope.dag,
      'report'
    );

    render(
      <MemoryRouter>
        <IncidentPolicyEditor
          draft={draft}
          providers={[]}
          allowInherit
          inheritTitle="DAG override"
          inheritDescription="DAG settings can inherit the project's."
          onChange={vi.fn()}
        />
      </MemoryRouter>
    );

    expect(screen.getAllByText('Inherit')[0]).toBeVisible();
    expect(screen.getByText('Parent routing is active.')).toBeVisible();
    expect(screen.queryByText(/^Send Incidents To$/)).not.toBeInTheDocument();
  });
});
