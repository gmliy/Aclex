from adapters.base import BasePlatformAdapter


class PinterestImageAdapter(BasePlatformAdapter):
    code = 'pinterest'
    name = 'Pinterest'
    media_type = 'image'
    engine_name = 'gallery-dl'
    version = "1.0.0"
    domains = ['pinterest.com', 'pin.it']
    capabilities = {'image_parse': True, 'image_download': True, 'gallery': True}
