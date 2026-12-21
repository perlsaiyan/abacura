-- Example Abacura Go Lua script (drop into ~/.config/abacura/scripts/)
-- Automatically hot-reloaded on save!

local kills = tonumber(state.get("kills") or "0") or 0

on_action("^(.+) is dead!", function(m, ctx)
    kills = kills + 1
    state.set("kills", tostring(kills))
    output(string.format("[tracker] Killed %s (total: %d)", m[1], kills))
    queue.add("get all.coins corpse", { q = "nco", dur = 0.5 })
end, { name = "kill_tracker", priority = 10 })

on_alias("kcount", function()
    output("Total recorded kills: " .. tostring(kills))
end)

on_command("ping", function(args)
    output("pong from Lua on session " .. session.name .. (args ~= "" and (" (" .. args .. ")") or ""))
end, "Test Lua custom command")
