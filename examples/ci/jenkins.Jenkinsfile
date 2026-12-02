pipeline {
  agent any
  stages {
    stage('Load test') {
      steps {
        sh 'go build -o classload ./cmd/classload '
        sh './classload mock --listen 127.0.0.1:8787 & sleep 1'
        sh './classload run examples/local.yaml --summary-json run.json'
        sh "./classload gate --summary run.json --threshold 'http_req_duration:p(95)<500' --junit junit.xml"
      }
      post { always { junit 'junit.xml' } }
    }
  }
}
