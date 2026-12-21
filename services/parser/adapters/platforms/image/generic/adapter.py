from adapters.base import BasePlatformAdapter


class GenericImageAdapter(BasePlatformAdapter):
    code = 'generic'
    name = 'Generic Image'
    media_type = 'image'
    engine_name = 'gallery-dl'
    version = "1.0.0"
    domains = ['*']
    capabilities = {'image_parse': True, 'image_download': True, 'gallery': True}
