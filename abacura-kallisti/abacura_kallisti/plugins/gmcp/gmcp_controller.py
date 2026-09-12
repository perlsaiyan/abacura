"""LOK GMCP plugin"""
from __future__ import annotations

from dataclasses import asdict

from rich.panel import Panel
from rich.pretty import Pretty

from abacura_kallisti.mud.gmcp import apply_package
from abacura_kallisti.plugins import LOKPlugin

from abacura.mud.options.gmcp import GMCPMessage
from abacura.plugins import command, CommandError
from abacura.plugins.events import event


class LOKGMCPController(LOKPlugin):
    """Converts core GMCP packages into typed LOK GMCP values"""

    @command(name="gmcp", override=True)
    def lok_gmcp_command(self, variable: str = '', core: bool = False) -> None:
        """
        Show GMCP values using typed LOK structure

        :param variable: Dotted path to view, e.g. vitals or vitals.hp.  Blank for all
        :param core: Show the raw abacura core packages instead of the typed values
        """
        if not self.core_gmcp.initialized:
            raise CommandError("GMCP not negotiated by this server")

        if core:
            values = self.core_gmcp.values
            if variable:
                values = values.get(variable, None)
        else:
            values = asdict(self.gmcp)
            for part in filter(None, variable.split(".")):
                if isinstance(values, dict) and part in values:
                    values = values[part]
                else:
                    raise CommandError(f"No GMCP value at '{variable}'")

        self.session.output(Panel(Pretty(values), highlight=True),
                            highlight=True, actionable=False)

    @event("core.gmcp", priority=1)
    def update_lok_gmcp(self, message: GMCPMessage):
        apply_package(self.gmcp, message.subtype, message.value)

    @event("core.gmcp.items", priority=1)
    def update_lok_items(self, message: GMCPMessage):
        # Core keeps every location it sees; we mirror only the ones Kallisti
        # actually sends, so an unmodelled location stays in core_gmcp.items.
        if hasattr(self.gmcp.items, message.subtype):
            setattr(self.gmcp.items, message.subtype, message.value)
