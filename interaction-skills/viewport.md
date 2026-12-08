# Viewport

Viewport and touch changes can move interactive elements. Recheck geometry after any resize or emulation change and before clicking.

## Touch emulation

Call `browser_cdp` with the applicable input for the task tab:

```json
{"method":"Emulation.setTouchEmulationEnabled","params":{"enabled":true,"maxTouchPoints":5}}
```

To disable touch emulation:

```json
{"method":"Emulation.setTouchEmulationEnabled","params":{"enabled":false}}
```

Chrome validates `maxTouchPoints` as 1–16 even when disabling. Omit it when turning off emulation. Use `options.allowResizing` when provisioning a cloud browser that needs viewport or device emulation.
