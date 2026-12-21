-- Legends of Kallisti starter Lua script: Corpse Looting & Sacrifice
-- Toggle with `#autoloot on|off`. Hot-reloads automatically when saved.

local autoloot = (state.get("autoloot") ~= "false")
local autosac  = (state.get("autosac") == "true")

on_action("^(.+) is dead!  R\\.I\\.P\\.", function(m)
    if not autoloot then
        return
    end
    queue.add("get all.coins corpse", { q = "nco", dur = 0.4, exclusive = true })
    if autosac then
        queue.add("sac corpse", { q = "nco", dur = 0.4, exclusive = true })
    end
end, { name = "lok_corpse_loot", priority = 20 })

on_command("autoloot", function(args)
    if args == "on" then
        autoloot = true
        state.set("autoloot", "true")
    elseif args == "off" then
        autoloot = false
        state.set("autoloot", "false")
    elseif args == "sac" then
        autosac = not autosac
        state.set("autosac", tostring(autosac))
    end
    output(string.format("# AutoLoot=%s AutoSac=%s", tostring(autoloot), tostring(autosac)))
end, "Toggle corpse looting/sacrifice (#autoloot [on|off|sac])")
