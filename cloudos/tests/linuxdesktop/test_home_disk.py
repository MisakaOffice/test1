import struct
import unittest
import uuid
import zlib

from home_disk import headers, HOME_START, TOTAL
from assemble import POOL_START


class HomeLayout(unittest.TestCase):
    def test_gpt_headers_match_crc_and_do_not_shift_the_pool(self):
        ids={k:str(uuid.uuid4()) for k in ('disk','esp','part','home')}
        front,back=headers(ids)
        for header,lba,alternate in [(front[512:1024],1,TOTAL-1),(back[-512:],TOTAL-1,1)]:
            self.assertEqual(header[:8],b'EFI PART')
            self.assertEqual(struct.unpack_from('<QQ',header,24),(lba,alternate))
            saved,=struct.unpack_from('<I',header,16)
            self.assertEqual(zlib.crc32(header[:16]+bytes(4)+header[20:92]),saved)
        table=front[1024:1024+16384]
        self.assertEqual(table,back[-33*512:-512]);self.assertEqual(zlib.crc32(table),struct.unpack_from('<I',front,512+88)[0])
        self.assertEqual(struct.unpack_from('<QQ',table,128+32),(POOL_START,HOME_START-1))
        self.assertEqual(struct.unpack_from('<Q',table,256+32)[0],HOME_START)
