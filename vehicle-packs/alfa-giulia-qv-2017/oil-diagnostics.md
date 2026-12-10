# Giulia Quadrifoglio 2.9L oil diagnostics

These read-only UDS identifiers were exercised on a 2017 Giulia Quadrifoglio
2.9L with ignition on and engine off. Evidence comes from the Oil-3 and Oil-4
exports from experiment build 34.1 and the owner's OBDLink comparison. The
original captures are retained separately in private project storage.

| Request | Address and observed decoding | Integration decision |
| --- | --- | --- |
| `22 3A 48` | `18DA17F1` → `18DAF117`. Decode the two bytes after `62 3A 48` as unsigned big-endian whole millimeters. `00 4B` and `00 49` match OBDLink's 75 mm and 73.0 mm. | Use `18DAF117` as the height source for this tested profile. The `18DAF110` response was `00 00` in both captures and its measurement validity is unknown. |
| `22 3A 41` | `18DA17F1` → `18DAF117` and `18DA10F1` → `18DAF110`. Decode the two bytes after `62 3A 41` as unsigned big-endian milliliters. Both returned `1D 3F` (7,487 mL) in Oil-3 and `1F 40` (8,000 mL) in Oil-4. | Preserve responder provenance. Treat agreeing replies as two reports of the ECU value for the same oil system. |
| `22 02 02` | Both targets returned `7F 22 31` (request out of range). | Leave this identifier disabled for the tested profile. No sump-temperature value was established. |

The factory documentation identifies ECM2 as the oil-level sensor owner.
`18DAF117` is the likely ECM2 based on previous bank-specific replies and the
height comparison. Retain the observed CAN address until the module identity
is established. Reuse the unsigned millimeter conversion for this tested
profile in place of build 34.1's provisional division by 32. Keep the original
bytes and historical decode provenance when replaying older exports.
Broader firmware applicability, measurement freshness, physical accuracy and
the factory MAX threshold remain unverified.

[Stellantis 2.9L oil-level sensor wiring](https://elearnediting.stellantis.com/eLearnSections/frmMainPage.aspx?langDesc=English&languageID=2&markID=2&modelID=952500000&nodeID=952008293&prodID=99&sectionName=Procedure&validityName=2.9+V6)
