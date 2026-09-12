"""GMCP telnet option processor

GMCP (Generic MUD Communication Protocol) carries JSON payloads of the form::

    <Package.SubPackage> <json value>

Unlike MSDP, decoding is fully generic - json handles the whole payload, so no
MUD-specific knowledge belongs in this file.  Interpreting what a package
*means* is the job of the MUD-specific module listening for the events below.
"""
from dataclasses import dataclass, field
import json
from typing import Any

from textual import log

from abacura.mud.options import IAC, SE, SB, TelnetOption
from abacura.mud import OutputMessage
from abacura.plugins.events import AbacuraMessage

GMCP = b'\xc9'

# Packages every MUD speaking GMCP is expected to understand.  MUD-specific
# additions belong in the `gmcp_packages` config key, not here.
DEFAULT_PACKAGES = ["Char 1", "Char.Items 1", "Char.Skills 1", "Comm.Channel 1", "Room 1"]

# Char.Items.List sends a whole location; Add/Remove/Update are deltas against it
ITEM_LIST = "Char.Items.List"
ITEM_DELTAS = {"Char.Items.Add", "Char.Items.Remove", "Char.Items.Update"}


def item_identity(item: dict) -> tuple | None:
    """What makes two item payloads the same item.

    The GMCP spec uses `id`; MUDs that describe worn equipment instead key on
    `slot`.  Items carrying neither (stacked inventory, say) have no identity -
    two of them are legitimately two items.
    """
    for key in ("id", "slot"):
        if key in item:
            return (key, item[key])
    return None


@dataclass
class GMCPMessage(AbacuraMessage):
    """
    GMCP event message

    :param event_type: defaults to core.gmcp
    :param subtype: the GMCP package name, e.g. Char.Vitals
    :param value: the decoded JSON payload
    :param oldvalue: the previous payload for this package, if any
    """
    event_type: str = "core.gmcp"
    subtype: str = ""
    value: Any = None
    oldvalue: Any = None


class GMCPOption(TelnetOption):
    """Handle GMCP TelnetOptions"""
    code: int = 201
    name: str = "GMCP"

    def __init__(self, handler, writer, session, packages: list[str] | None = None):
        self.hexcode = GMCP
        self.handler = handler
        self.writer = writer
        self.session = session
        self.packages = DEFAULT_PACKAGES if packages is None else list(packages)
        self.values: dict[str, Any] = {}
        # merged view of Char.Items.*, keyed by location ("worn", "inv", "room")
        self.items: dict[str, list[dict]] = {}
        self.initialized: bool = False

    def send(self, package: str, payload: Any = None) -> None:
        """Send a GMCP packet to the server"""
        data = package.encode("UTF-8")
        if payload is not None:
            data += b' ' + json.dumps(payload, separators=(',', ':')).encode("UTF-8")
        # IAC in the payload must be doubled so it isn't read as a command
        self.writer(IAC + SB + self.hexcode + data.replace(IAC, IAC + IAC) + IAC + SE,
                    echo_color='')

    def will(self) -> None:
        """Server offers GMCP - accept and declare what we want"""
        self.writer(IAC + b'\xfd' + self.hexcode, echo_color='')

        self.send("Core.Hello", {"client": "Abacura", "version": "0.0.15"})
        self.send("Core.Supports.Set", self.packages)
        self.initialized = True
        log.info(f"GMCP initialized with {len(self.packages)} packages")

    def supports_add(self, packages: list[str]) -> None:
        """Subscribe to additional packages after the initial handshake"""
        for package in packages:
            if package not in self.packages:
                self.packages.append(package)
        self.send("Core.Supports.Add", packages)

    def apply_item_delta(self, package: str, value: Any) -> str | None:
        """Fold a Char.Items.* packet into the merged per-location item list.

        Returns the location that changed, or None if the packet was unusable.
        """
        if not isinstance(value, dict):
            return None

        location = value.get("location", "")

        if package == ITEM_LIST:
            self.items[location] = list(value.get("items", []))
            return location

        item = value.get("item")
        if not isinstance(item, dict):
            return None

        items = self.items.setdefault(location, [])
        identity = item_identity(item)
        index = None
        if identity is not None:
            index = next((i for i, existing in enumerate(items)
                          if item_identity(existing) == identity), None)

        if package == "Char.Items.Remove":
            if index is not None:
                items.pop(index)
            elif item in items:
                # no identity to match on, so drop one exact copy
                items.remove(item)
        else:
            # Add, or Update for something we have not seen yet
            if index is not None:
                items[index] = item
            else:
                items.append(item)

        return location

    def sb(self, sb) -> None:
        """IAC SB handler - decode one GMCP packet"""
        # strip the option code the telnet reader leaves on the front
        sb = sb[1:]

        package, _, payload = sb.partition(b' ')
        package = package.decode("UTF-8", errors="replace").strip()

        if not package:
            self.handler(f"GMCP: empty package in {sb!r}")
            return

        if payload.strip():
            try:
                value = json.loads(payload.decode("UTF-8", errors="replace"))
            except (json.JSONDecodeError, UnicodeDecodeError) as exc:
                # Don't let one bad packet kill the session
                self.handler(f"GMCP: bad payload for {package}: {exc}")
                log.warning(f"GMCP decode failed for {package}: {payload!r}")
                return
        else:
            value = None

        oldvalue = self.values.get(package)
        self.values[package] = value

        # Write into the output log for debugging timing issues
        self.session.outputlog(OutputMessage(f"!GMCP_{package}={payload.decode(errors='replace')}"))

        # Two dispatches, mirroring MSDP: all-package listeners first
        msg = GMCPMessage(subtype=package, value=value, oldvalue=oldvalue)
        self.session.dispatch(msg)
        # then package-specific listeners
        msg.event_type = f"core.gmcp.{package}"
        self.session.dispatch(msg)

        # Char.Items.* only makes sense merged, so publish the folded list too.
        # Lowercase event name cannot collide with a GMCP package.
        if package == ITEM_LIST or package in ITEM_DELTAS:
            location = self.apply_item_delta(package, value)
            if location is not None:
                self.session.dispatch(GMCPMessage(
                    event_type="core.gmcp.items", subtype=location,
                    value=self.items.get(location, [])))
