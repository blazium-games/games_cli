-- Spec for lives gift recipients. These tests fail while a recipient string is stored and claimed by prefix.
-- A recipient has to be one other player's id: empty, the caller, a colon, a slash, or a string that
-- merely starts with the caller id is refused, and nothing is written. One sender can leave one heart
-- for one recipient on one UTC day. Claiming credits a gift only when the recipient is exactly the caller.
local function who()
    return "u" .. std.crypto.random_hex(6)
end

local function status(user)
    return t.call("lives/status", { user = user, method = "GET" }).body.data
end

local function coins(user)
    local body = t.call("economy/state", { user = user, method = "GET" }).body
    local wallet = type(body) == "table" and type(body.data) == "table" and body.data.wallet or {}
    return wallet.coins or 0
end

local function spend_all(user)
    local max = status(user).max
    for _ = 1, max do
        t.eq(t.call("lives/spend", { user = user }).status, 200)
    end
    t.eq(status(user).lives, 0)
    return max
end

local function data_of(res)
    if type(res.body) == "table" and type(res.body.data) == "table" then
        return res.body.data
    end
    return {}
end

return {
    -- A caller who is out of lives cannot mint a full bar by addressing the gift to their own id plus
    -- a colon and a suffix. Each of those sends must be refused before a channel key or the daily
    -- counter changes, and claim must add nothing. Refill stays unpaid.
    suffix_on_own_id_does_not_refill_lives = function()
        local ada = who()
        spend_all(ada)
        t.eq(coins(ada), 0)
        t.eq(t.call("lives/refill", { user = ada }).status, 402)

        -- 20 is the highest plan's daily gift cap. Every suffix must be refused, on every plan.
        local cap = 20
        local sends = {}
        for i = 1, cap do
            sends[i] = t.call("lives/gift_send", { user = ada, body = { to = ada .. ":" .. i } })
        end
        local claimed = t.call("lives/gift_claim", { user = ada })
        local after = data_of(claimed)
        local sent_statuses = {}
        local want_statuses = {}
        for i = 1, cap do
            sent_statuses[tostring(i)] = sends[i].status
            want_statuses[tostring(i)] = 400
        end
        t.eq({
            claimed = after.claimed,
            lives = after.lives,
            gifts_sent_today = status(ada).gifts_sent_today,
            coins = coins(ada),
            refill = t.call("lives/refill", { user = ada }).status,
            sends = sent_statuses,
        }, {
            claimed = 0,
            lives = 0,
            gifts_sent_today = 0,
            coins = 0,
            refill = 402,
            sends = want_statuses,
        }, "own id with a colon suffix")
    end,

    -- One sender, one recipient, one UTC day: extra suffixes on that recipient must not add hearts.
    one_sender_gives_one_recipient_one_heart = function()
        local ada, bob = who(), who()
        spend_all(bob)
        local legit = t.call("lives/gift_send", { user = ada, body = { to = bob } })
        -- One real recipient plus 19 suffixes is the Scale daily cap of 20.
        local extra = 19
        local suffixes = {}
        local suffix_statuses = {}
        local want_statuses = {}
        for i = 1, extra do
            suffixes[i] = t.call("lives/gift_send", { user = ada, body = { to = bob .. ":" .. i } })
            suffix_statuses[tostring(i)] = suffixes[i].status
            want_statuses[tostring(i)] = 400
        end
        local claimed = data_of(t.call("lives/gift_claim", { user = bob }))
        t.eq({
            legit = legit.status,
            claimed = claimed.claimed,
            lives = claimed.lives,
            gifts_sent_today = status(ada).gifts_sent_today,
            again = data_of(t.call("lives/gift_claim", { user = bob })).claimed,
            sender_claim = data_of(t.call("lives/gift_claim", { user = ada })).claimed,
            suffixes = suffix_statuses,
        }, {
            legit = 200,
            claimed = 1,
            lives = 1,
            gifts_sent_today = 1,
            again = 0,
            sender_claim = 0,
            suffixes = want_statuses,
        }, "suffixes on one recipient")
    end,

    -- A second send to the same recipient on the same day overwrites the one heart.
    same_recipient_same_day_is_one_heart = function()
        local ada, bob = who(), who()
        spend_all(bob)
        t.eq(t.call("lives/gift_send", { user = ada, body = { to = bob } }).status, 200)
        local again = t.call("lives/gift_send", { user = ada, body = { to = bob } })
        local claimed = data_of(t.call("lives/gift_claim", { user = bob }))
        t.eq({
            again = again.status,
            claimed = claimed.claimed,
            lives = claimed.lives,
        }, {
            again = 200,
            claimed = 1,
            lives = 1,
        }, "repeat send to the same recipient")
    end,

    -- Empty, the caller, a slash, or a string that only starts with the caller id is refused, and the
    -- refusal writes nothing the caller or the other player can claim.
    recipient_must_be_another_players_id = function()
        local ada, bob = who(), who()
        spend_all(ada)
        spend_all(bob)
        local cases = {
            { name = "missing", body = {} },
            { name = "empty", body = { to = "" } },
            { name = "self", body = { to = ada } },
            { name = "self_prefix", body = { to = ada .. "x" } },
            { name = "self_colon", body = { to = ada .. ":1" } },
            { name = "self_slash", body = { to = ada .. "/1" } },
            { name = "other_colon", body = { to = bob .. ":1" } },
            { name = "other_slash", body = { to = bob .. "/1" } },
        }
        local statuses = {}
        for _, case in ipairs(cases) do
            statuses[case.name] = t.call("lives/gift_send", { user = ada, body = case.body }).status
        end
        local ada_claim = data_of(t.call("lives/gift_claim", { user = ada }))
        local bob_claim = data_of(t.call("lives/gift_claim", { user = bob }))
        local legit = t.call("lives/gift_send", { user = ada, body = { to = bob } })
        local bob_after = data_of(t.call("lives/gift_claim", { user = bob }))
        t.eq({
            statuses = statuses,
            gifts_sent_before_legit = status(ada).gifts_sent_today - (legit.status == 200 and 1 or 0),
            ada_claimed = ada_claim.claimed,
            ada_lives = ada_claim.lives,
            bob_claimed_from_bad = bob_claim.claimed,
            legit = legit.status,
            bob_claimed_after = bob_after.claimed,
            bob_lives_after = bob_after.lives,
            coins = coins(ada),
        }, {
            statuses = {
                missing = 400,
                empty = 400,
                self = 400,
                self_prefix = 400,
                self_colon = 400,
                self_slash = 400,
                other_colon = 400,
                other_slash = 400,
            },
            gifts_sent_before_legit = 0,
            ada_claimed = 0,
            ada_lives = 0,
            bob_claimed_from_bad = 0,
            legit = 200,
            bob_claimed_after = 1,
            bob_lives_after = 1,
            coins = 0,
        }, "recipient shape")
    end,
}
