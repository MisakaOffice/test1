import unittest

from installed_evidence import check_timeline


class TimelineTest(unittest.TestCase):
    def test_only_guest_requested_roundtrip_with_final_screenshot(self):
        def click():
            return [{'execute':'input-send-event','arguments':{'events':[{'type':'btn','data':{'button':'left','down':down}}]}} for down in (True,False)]
        reset={'event':'RESET','data':{'guest':True,'reason':'guest-reset'}}
        frame={'execute':'screendump','arguments':{'filename':'/trial/frame.png','format':'png'},'id':9}
        reply={'id':9,'return':{}}
        valid=click()+click()+click()+[reset,reset,frame,reply]
        self.assertEqual(check_timeline(valid,'frame.png'),(3,2))
        for wrong in (valid[2:],valid[:-1], valid[:-2], valid[:6]+[reset,frame,reply,reset],
                      valid[:7]+[{'event':'RESET','data':{'guest':False}},frame,reply],
                      valid[:7]+[{'execute':'system_reset'}]+valid[7:],
                      valid[:7]+[{'event':'SHUTDOWN'}]+valid[7:]):
            with self.assertRaises(ValueError):check_timeline(wrong,'frame.png')
