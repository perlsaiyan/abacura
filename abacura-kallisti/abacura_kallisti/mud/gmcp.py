"""Typed GMCP structures for Legends of Kallisti

The core GMCP option decodes packets generically; this is where we say what
Kallisti's packages *mean*.

Note what this does NOT do, unlike TypedMSDP: coerce strings to ints.  MSDP
sends every value as a string, so TypedMSDP had to carry a field-type table
and convert.  GMCP sends real JSON types - `"hp":9276` is already an int - so
the conversion layer is dead weight here and is left out deliberately.

What remains worth doing is the same as MSDP: give the values names, rename
the ones that collide with Python keywords, and - importantly - survive
packages and fields the server adds without warning.  A client that dies
rather than ignoring an unknown variable is the bug; see the note in
msdp_controller.py about BANK_QPOINTS.
"""
from dataclasses import dataclass, field, fields
from typing import Any

# Field renames for names Python will not accept as attributes
RENAMES = {"class": "cls", "int": "int_", "str": "str_"}


@dataclass(slots=True)
class GMCPVitals:
    hp: int = 0
    mana: int = 0
    stamina: int = 0
    maxhp: int = 0
    maxmana: int = 0
    maxstamina: int = 0


@dataclass(slots=True)
class GMCPBase:
    cls: str = ""
    level: int = 0
    race: str = ""
    remort_laps_total: int = 0
    remort_levels: Any = None


@dataclass(slots=True)
class GMCPStats:
    ac: int = 0
    con: int = 0
    damroll: int = 0
    dex: int = 0
    hitroll: int = 0
    int_: int = 0
    luk: int = 0
    str_: int = 0
    wis: int = 0


@dataclass(slots=True)
class GMCPStatus:
    alignment: int = 0
    bardsong: str = ""
    hunger: int = 0
    position: str = ""
    ranged: Any = None
    stance: str = ""
    thirst: int = 0
    whoflags: str = ""
    wimpy: int = 0


@dataclass(slots=True)
class GMCPWorth:
    bank_gold: int = 0
    bank_qpoints: int = 0
    gold: int = 0
    practice: int = 0
    qpoints: int = 0


@dataclass(slots=True)
class GMCPExperience:
    experience: int = 0
    experience_max: int = 0
    experience_tnl: int = 0
    hero_points: int = 0
    hero_points_tnl: int = 0
    noble_points: int = 0
    noble_points_tnl: int = 0


@dataclass(slots=True)
class GMCPCombat:
    fighting: bool = False
    health: int = 0
    level: int = 0
    number: int = 0
    opponent: str = ""
    stamina: int = 0


@dataclass(slots=True)
class GMCPGroup:
    grouped: bool = False
    level: int = 0
    members: list = field(default_factory=list)


@dataclass(slots=True)
class GMCPName:
    name: str = ""
    fullname: str = ""


@dataclass(slots=True)
class GMCPItems:
    """Merged equipment, kept per location by the core option.

    Kallisti only sends location "worn" - its GMCP guide documents no other,
    and none has appeared in live traffic.  Core keeps whatever locations
    arrive in core_gmcp.items; adding one here is a one-line change if the
    server ever grows inventory or room items.
    """
    worn: list = field(default_factory=list)


@dataclass(slots=True)
class TypedGMCP:
    """Kallisti's GMCP packages, named.

    Package-to-attribute mapping lives in PACKAGE_MAP below; anything the
    server sends that is not mapped lands in `unknown` rather than raising.
    """
    vitals: GMCPVitals = field(default_factory=GMCPVitals)
    base: GMCPBase = field(default_factory=GMCPBase)
    stats: GMCPStats = field(default_factory=GMCPStats)
    maxstats: GMCPStats = field(default_factory=GMCPStats)
    permstats: GMCPStats = field(default_factory=GMCPStats)
    status: GMCPStatus = field(default_factory=GMCPStatus)
    worth: GMCPWorth = field(default_factory=GMCPWorth)
    experience: GMCPExperience = field(default_factory=GMCPExperience)
    combat: GMCPCombat = field(default_factory=GMCPCombat)
    group: GMCPGroup = field(default_factory=GMCPGroup)
    name: GMCPName = field(default_factory=GMCPName)
    items: GMCPItems = field(default_factory=GMCPItems)
    affects: list = field(default_factory=list)
    mount: str = ""
    room: dict = field(default_factory=dict)
    other_players: list = field(default_factory=list)
    server: dict = field(default_factory=dict)
    account: dict = field(default_factory=dict)
    unknown: dict = field(default_factory=dict)


# GMCP package -> TypedGMCP attribute.  Packages holding a single interesting
# key unwrap it (Char.Affects -> affects, Char.Mount -> mounted).
PACKAGE_MAP = {
    "Char.Vitals": "vitals",
    "Char.Base": "base",
    "Char.Stats": "stats",
    "Char.MaxStats": "maxstats",
    "Char.PermStats": "permstats",
    "Char.Status": "status",
    "Char.Worth": "worth",
    "Char.Experience": "experience",
    "Char.Combat": "combat",
    "Char.Group": "group",
    "Char.Name": "name",
    "Room.Info": "room",
    "Room.OtherPlayers": "other_players",
    "Server": "server",
    "Account": "account",
}

# Packages that are a wrapper around one value we want lifted out
UNWRAP = {"Char.Affects": ("affects", "affects"), "Char.Mount": ("mount", "mounted")}

# Handled by the core option's delta merge and delivered as core.gmcp.items,
# so they are known-but-not-ours rather than unknown.
ITEM_PACKAGES = {"Char.Items.List", "Char.Items.Add", "Char.Items.Remove", "Char.Items.Update"}


def apply_package(gmcp: TypedGMCP, package: str, value: Any) -> str | None:
    """Fold one decoded GMCP packet into the typed structure.

    Returns the attribute that changed, or None if the package is unmapped.
    Unknown packages and unknown fields are recorded, never fatal.
    """
    if package in ITEM_PACKAGES:
        return None

    if package in UNWRAP:
        attr, key = UNWRAP[package]
        setattr(gmcp, attr, value.get(key) if isinstance(value, dict) else value)
        return attr

    attr = PACKAGE_MAP.get(package)
    if attr is None:
        gmcp.unknown[package] = value
        return None

    target = getattr(gmcp, attr)

    # plain dict/list attributes take the payload as-is
    if not hasattr(target, "__dataclass_fields__"):
        setattr(gmcp, attr, value)
        return attr

    if not isinstance(value, dict):
        return attr

    known = {f.name for f in fields(target)}
    for key, val in value.items():
        name = RENAMES.get(key, key)
        if name in known:
            setattr(target, name, val)
        else:
            # Server added a field we do not model yet - keep it, don't die
            gmcp.unknown.setdefault(package, {})[key] = val

    return attr
