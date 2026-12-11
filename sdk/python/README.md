# agents_operator_plugin (Python)

One file, standard library only: the client side of the agents-operator plugin contract
([docs/PLUGINS.md](../../docs/PLUGINS.md)). Copy `agents_operator_plugin.py` into your plugin.

```python
import os
from agents_operator_plugin import PluginClient

client = PluginClient(os.environ["AGENTS_OPERATOR_URL"], os.environ["AGENTS_OPERATOR_PLUGIN_TOKEN"])
client.start({
    "name": "my-service",
    "title": "My service",
    "events": [{"type": "item.created", "title": "New item"}],
})
if client.emit({"type": "item.created", "dedupe_key": "item:42", "subject": "Item 42", "text": "..."}):
    pass  # settled: move your cursor past this event
```

`emit()` returns `True` when the hub has the events (or refused them for good, logged) and `False` when they should
be sent again later; resending is harmless thanks to the `dedupe_key`. icloud-mcp
([dseif0x/icloud-mcp](https://github.com/dseif0x/icloud-mcp)) is a complete example.
