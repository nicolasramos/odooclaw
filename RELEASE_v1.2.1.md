# OdooClaw 1.2.1

Fecha: 2026-11-30.

## Lo que entra

- **dev_view**: herramienta generica que construye vistas heredadas a partir de parametros (modelo, tipo, columnas, dominio, orden, agrupacion, menu). El modelo no escribe XML nunca. Cubre list, form y kanban, crea campos nuevos con help y propone vista, accion y menu.
- **Seleccion de herramientas por turno**: el motor elige una lista corta (12 por defecto) con nucleo fijo y busqueda por el texto del mensaje, y deja el catalogo completo accesible con find_tools. Configurable con tools.selection.mode (dynamic por defecto, all como escape). Telemetria de ahorro por turno.
- **dev_view rechaza campos inexistentes**: valida cada columna contra los campos reales del modelo antes de proponer y devuelve sugerencias. Nunca deja un cambio validated con campos inventados.
- **Apply atomico de vistas**: valida el arch contra el modelo antes de crear nada, tambien dentro de subvistas x2many, y borra lo creado si el apply falla. No quedan vistas huerfanas.
- **Guarda de veracidad**: si la respuesta final afirma haber creado o aplicado algo y en el run no hay ninguna aplicacion real, el motor la corrige con el motivo del ultimo error antes de publicarla.
- **Walker de vistas**: los marcadores position de archs heredados se validan contra el modelo de la vista, no contra el comodelo.

## Verificacion

- Motor: go build, go vet y go test en verde (50 paquetes).
- Modulo: 22 tests, 0 fallos en Odoo 18.
- Staging: prueba en vivo desde el chatter con LFM3 1.7B, seleccion dinamica 12/173 y rechazo de columnas inventadas verificado en los logs.

## Notas

- El modelo por defecto del repositorio sigue vacio; en staging se usa LFM3-1.7B-MLX-4bit.
- Los modelos pequenos probados (Hammer, Phi-4-mini, Granite, Gemma 4 E4B, Qwen 3.5, LFM3 VL/Omni) no completan la tarea con este prompt; la familia LFM3 1.7B es la unica que llega a usar las herramientas correctas.
