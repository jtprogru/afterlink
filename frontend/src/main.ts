import { createApp } from 'vue'
import '../../internal/web/static/css/base.css'
import '../../internal/web/static/css/layout.css'
import '../../internal/web/static/css/lists.css'
import '../../internal/web/static/style.css'
import '../../internal/web/static/feeds.css'
import '../../internal/web/static/processing.css'
import '../../internal/web/static/reading.css'
import '../../internal/web/static/dashboard.css'
import App from './App.vue'
import Icon from './Icon.vue'
import Metadata from './Metadata.vue'
import Modal from './Modal.vue'
import InfoPanel from './InfoPanel.vue'
import Views from './Views.vue'
import Pager from './Pager.vue'

const app = createApp(App)
app.component('InfoPanel',InfoPanel).component('Icon',Icon).component('Metadata',Metadata).component('Modal',Modal).component('Views',Views).component('Pager',Pager)
app.mount('#app')

declare module 'vue' {
  interface GlobalComponents {
    Icon:typeof Icon
    Metadata:typeof Metadata
    Modal:typeof Modal
    InfoPanel:typeof InfoPanel
    Views:typeof Views
    Pager:typeof Pager
  }
}
