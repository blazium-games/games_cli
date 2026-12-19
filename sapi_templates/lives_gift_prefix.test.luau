-- A heart sent to "<player id>:<suffix>" must not come back as a refill.
-- Claim may credit a key only when the recipient is exactly the caller and the
-- rest of the key is one day field and one sender field. A key that only
-- shares the caller's prefix is left untouched.
local function who()
    return "u" .. std.crypto.random_hex(6)
end

local function status(user)
    return t.call("lives/status", { user = user, method = "GET" }).body.data
end

local function spend_all(user)
    for _ = 1, 5 do
        t.eq(t.call("lives/spend", { user = user }).status, 200)
    end
    t.eq(status(user).lives, 0)
end

local function day_now()
    return math.floor(std.time.now() / 86400)
end

return {
    -- The exact id is already refused. Repeating that comparison is not the bug.
    exact_self_gift_is_rejected_and_stores_nothing = function()
        local ada = who()
        spend_all(ada)
        local sent = t.call("lives/gift_send", { user = ada, body = { to = ada } })
        t.eq(sent.status, 400, "exact self gift")
        t.eq(sent.body.error.key, "self_gift")
        t.eq(status(ada).gifts_sent_today, 0)
        t.eq(status(ada).lives, 0)
        local claimed = t.call("lives/gift_claim", { user = ada })
        t.eq(claimed.body.data.claimed, 0)
        t.eq(claimed.body.data.lives, 0)
    end,

    -- Attack: recipient is the caller id, a colon, and a short suffix.
    id_colon_suffix_does_not_send_or_refill = function()
        local ada = who()
        spend_all(ada)
        local sent = t.call("lives/gift_send", { user = ada, body = { to = ada .. ":x" } })
        t.eq(sent.status, 400, "suffix self gift status")
        t.eq(sent.body.error.key, "self_gift")
        t.eq(status(ada).gifts_sent_today, 0, "suffix send must not consume the daily cap")
        t.eq(status(ada).lives, 0)
        local claimed = t.call("lives/gift_claim", { user = ada })
        t.eq(claimed.status, 200)
        t.eq(claimed.body.data.claimed, 0, "suffix gift must not be claimed")
        t.eq(claimed.body.data.lives, 0, "suffix gift must not restore lives")
    end,

    -- A bare trailing colon is the same bypass with an empty suffix.
    id_trailing_colon_does_not_send_or_refill = function()
        local ada = who()
        spend_all(ada)
        local sent = t.call("lives/gift_send", { user = ada, body = { to = ada .. ":" } })
        t.eq(sent.status, 400, "trailing colon")
        t.eq(sent.body.error.key, "self_gift")
        local claimed = t.call("lives/gift_claim", { user = ada })
        t.eq(claimed.body.data.claimed, 0)
        t.eq(claimed.body.data.lives, 0)
        t.eq(status(ada).gifts_sent_today, 0)
    end,

    -- Five suffixed sends are a full free-plan bar if each one is credited.
    five_suffix_gifts_do_not_fill_the_bar_or_spend_the_cap = function()
        local ada, bob = who(), who()
        spend_all(ada)
        for i = 1, 5 do
            local sent = t.call("lives/gift_send", { user = ada, body = { to = ada .. ":g" .. i } })
            t.eq(sent.status, 400, "suffix gift " .. i)
            t.eq(sent.body.error.key, "self_gift")
        end
        t.eq(status(ada).gifts_sent_today, 0)
        t.eq(status(ada).lives, 0)
        local claimed = t.call("lives/gift_claim", { user = ada })
        t.eq(claimed.body.data.claimed, 0)
        t.eq(claimed.body.data.lives, 0, "daily gift cap must not refill the bar")
        -- A refused self-prefix send must not burn the gift that a friend can still receive.
        local real = t.call("lives/gift_send", { user = ada, body = { to = bob } })
        t.eq(real.status, 200, "a real recipient still accepts a heart")
        t.eq(real.body.data.gifts_sent_today, 1)
    end,

    -- "ada" followed by more id characters is a different recipient. The claim
    -- prefix is "gift:<id>:", so this key must not refill the sender either.
    recipient_with_extra_id_characters_is_not_a_self_gift = function()
        local ada = who()
        spend_all(ada)
        local sent = t.call("lives/gift_send", { user = ada, body = { to = ada .. "x" } })
        t.eq(sent.status, 200, "longer id is another recipient")
        local claimed = t.call("lives/gift_claim", { user = ada })
        t.eq(claimed.body.data.claimed, 0)
        t.eq(claimed.body.data.lives, 0)
        t.eq(status(ada).gifts_sent_today, 1)
    end,

    -- Claim lists by prefix. Credit the friend's real gift and leave every
    -- other key that merely starts with that prefix where it is.
    claim_credits_only_a_well_formed_gift_key = function()
        local ada, bob = who(), who()
        spend_all(bob)
        local day = day_now()
        local real = t.call("lives/gift_send", { user = ada, body = { to = bob } })
        t.eq(real.status, 200)
        local malformed = "gift:" .. bob .. ":x:" .. day .. ":" .. bob
        local foreign = "gift:" .. bob .. ":not-a-day:other"
        data.channel:set(malformed, { from = bob, at = std.time.now() })
        data.channel:set(foreign, { from = "other", at = std.time.now() })
        local claimed = t.call("lives/gift_claim", { user = bob })
        t.eq(claimed.status, 200)
        t.eq(claimed.body.data.claimed, 1, "only the well-formed gift is credited")
        t.eq(claimed.body.data.lives, 1, "the prefix sibling must not add a life")
        t.ok(data.channel:get(malformed) ~= nil, "malformed key must not be deleted")
        t.ok(data.channel:get(foreign) ~= nil, "unstructured key must not be deleted")
        local again = t.call("lives/gift_claim", { user = bob })
        t.eq(again.body.data.claimed, 0)
        t.eq(again.body.data.lives, 1)
    end,

    -- Paying for a refill is unchanged: an empty wallet still cannot buy lives.
    refill_still_charges_coins = function()
        local ada = who()
        t.eq(t.call("lives/spend", { user = ada }).status, 200)
        local refill = t.call("lives/refill", { user = ada })
        t.eq(refill.status, 402)
        t.eq(refill.body.error.key, "insufficient_funds")
        t.eq(status(ada).lives, 4)
    end,
}
