# Health Vietnam Zero-Auth Remote MCP Example

Demonstrates calling public, zero-auth Streamable HTTP MCP tools on
[Health Vietnam](https://github.com/healthvietnam/healthvietnam.com)
(`https://healthvietnam.com/mcp`) using Dagu's `mcp.call` action without API keys.

## What This Workflow Does

1. **`search_guides`**: Queries `search_medical_guides` for evidence-based
   medical reference articles (default `TOPIC=hypertension`, `LANG=en`).
2. **`bmi_methodology`**: Retrieves formula documentation and citations via
   `get_clinical_methodology` for the WHO Asia-Pacific BMI/BMR/TDEE calculator.
3. **`print_summary`**: Prints both JSON payloads to stdout.

## Run

```bash
dagu start examples/health-vietnam-mcp/mcp-call.yaml
dagu start --params "TOPIC=diabetes LANG=vi" examples/health-vietnam-mcp/mcp-call.yaml
```

## Notes

- Zero authentication required (`12` read-only reference tools exposed at `https://healthvietnam.com/mcp`).
- Informational medical reference only — not for clinical diagnosis or personal PHI/PII submission.
- Source directory, 5 `SKILL.md` clinical/nutrition skills, 16 free WHO Asia-Pacific calculators, and 15-language reference index (`CC BY 4.0`): https://github.com/healthvietnam/healthvietnam.com
