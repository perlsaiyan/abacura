-- Legends of Kallisti starter Lua script: Auto-Buff
-- Toggle with `#autobuf on|off` or edit the `buffs` table and save for instant hot-reload.

local enabled = (state.get("autobuf_enabled") == "true")

-- Map of spell/affect name (lowercase) -> command to refresh it
local buffs = {
    ["sanctuary"] = "cast 'sanctuary'",
    ["armor"]     = "cast 'armor'",
    ["bless"]     = "cast 'bless'",
}

local function check_affects(affects)
    if not enabled or type(affects) ~= "table" then
        return
    end
    for affect_name, cmd in pairs(buffs) do
        local found = false
        for k, v in pairs(affects) do
            if type(k) == "string" and string.lower(k) == affect_name then
                local hrs = tonumber(v) or 0
                if hrs > 1 then
                    found = true
                end
            elseif type(v) == "table" and v.name and string.lower(v.name) == affect_name then
                if (tonumber(v.duration or v.hours) or 0) > 1 then
                    found = true
                end
            end
        end
        if not found then
            queue.add(cmd, { q = "nco", dur = 2.0, exclusive = true })
        end
    end
end

on_event("msdp.AFFECTS", check_affects)
on_event("gmcp.Char.Affects", function(payload)
    if type(payload) == "table" and payload.affects then
        check_affects(payload.affects)
    end
end)

on_command("autobuf", function(args)
    if args == "on" then
        enabled = true
        state.set("autobuf_enabled", "true")
    elseif args == "off" then
        enabled = false
        state.set("autobuf_enabled", "false")
    end
    output("# AutoBuf is " .. (enabled and "ON" or "OFF"))
end, "Toggle Kallisti auto-buffing (#autobuf [on|off])")
