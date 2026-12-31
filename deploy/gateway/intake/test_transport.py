import unittest
from transport import permitted


class TransportTest(unittest.TestCase):
    def test_selection(self):
        old = {'id': 50, 'revision': 'a'}
        new = {'id': 52, 'revision': 'b'}
        policy = {'after': 51, 'approved': [old]}
        self.assertTrue(permitted([old, new], policy))
        for rejected in ([], [dict(old,revision='b')], [new, new], [dict(new, id=True)],
                         [dict(old, id=51)], [dict(new, extra=True)], [new]*33):
            self.assertFalse(permitted(rejected, policy))


if __name__ == '__main__':
    unittest.main()
