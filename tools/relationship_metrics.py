"""Single-label instruction scoring. Exclude uncertain labels upstream."""


def relationships(correct, wrong, missed, false_positive, true_negative):
    counts = correct, wrong, missed, false_positive, true_negative
    if any(type(n) is not int or n < 0 for n in counts):
        raise ValueError("expected nonnegative integer counts")

    def ratio(n, d):
        return n / d if d else None

    predicted = correct + wrong + false_positive
    expected = correct + wrong + missed
    negatives = true_negative + false_positive
    return dict(
        precision=ratio(correct, predicted),
        recall=ratio(correct, expected),
        f1=ratio(2 * correct, predicted + expected),
        accuracy=ratio(correct + true_negative, expected + negatives),
        specificity=ratio(true_negative, negatives),
        fpr=ratio(false_positive, negatives),
        relationship_fp=wrong + false_positive,
        relationship_fn=wrong + missed,
    )
