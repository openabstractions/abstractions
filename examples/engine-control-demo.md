# Share a graphics card between Lemonade and ComfyUI

Use a Windows x64 test machine with a supported GPU, OA's installed Lemonade
image provider, and ComfyUI with its OA integration. Prepare both models and
choose workloads whose combined graphics memory would exceed the available
room on the same card. The runtime can ask apps holding its leases to give
memory back. Other programs' memory can still limit the run.

1. Generate a picture through OA's Lemonade image provider. When the request
   finishes and its engine still holds the card, open **Device** in the Panel.
   Copy the JSON below the measurement sentence in **Technical details**
   to `before.json`.
2. Queue a render in ComfyUI. In the Panel's **Activity** log, look for
   **Memory freed for another load** (`resource.freed`) for this allocation.
3. While the ComfyUI lease is visible on the same card, save that card's
   **Technical details** JSON as `after.json`. Check that the render produced
   an image in ComfyUI.
4. Export the person's log with its lease IDs:

```console
openabstractions logs package --private --out demo-logs.zip
```

In `records.ndjson` inside the ZIP, find the row for the event from step 2.
Save its inner `record` object as `freed.json`. Compare the three records:

```console
python examples/engine_control_demo.py before.json freed.json after.json
```

The report gives measured bytes for the old lease before and after the
handover, bytes the broker confirmed it freed, and measured bytes for
the new lease. Keep the report with the output image and the exact installed
package versions. The input files contain private process details. Keep them
on the test machine.

The checker verifies consistency between the three captured records.
