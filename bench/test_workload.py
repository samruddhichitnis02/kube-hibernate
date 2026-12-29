from workload import MODELS, build


def test_same_seed_same_traffic():
    assert build("bursty", 1) == build("bursty", 1)
    assert build("bursty", 1) != build("bursty", 2)


def test_popularity_is_uneven():
    n = {m: sum(r.model == m for s in range(1, 9) for r in build("bursty", s)) for m in MODELS}
    assert n[MODELS[0]] > n[MODELS[1]] > n[MODELS[2]] > n[MODELS[3]] > 0


def test_switching_changes_model_often():
    r = build("switching", 1)
    switches = sum(a.model != b.model for a, b in zip(r, r[1:]))
    assert switches > 20 and [x.t for x in r] == sorted(x.t for x in r)
