import unittest

from relationship_metrics import relationships


class TestMetrics(unittest.TestCase):
    def test_wrong_is_two_relationship_errors(self):
        m = relationships(3, 1, 0, 0, 2)
        self.assertEqual(m['f1'], .75)
        self.assertEqual(m['accuracy'], 5/6)
        self.assertEqual(m['fpr'], 0)

    def test_harmonic(self):
        for counts in ((7, 2, 3, 4, 9), (8, 0, 0, 1, 0), (2, 3, 0, 0, 0)):
            m = relationships(*counts)
            p, r = m['precision'], m['recall']
            self.assertAlmostEqual(m['f1'], 2*p*r/(p+r))

    def test_empty(self):
        self.assertIsNone(relationships(0, 0, 0, 0, 5)['f1'])
        self.assertEqual(relationships(0, 0, 4, 0, 1)['f1'], 0)
        with self.assertRaises(ValueError):
            relationships(0, -1, 0, 0, 0)
