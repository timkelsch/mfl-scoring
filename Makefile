.PHONY: build

AWS_REGION=us-east-1
AWS_ACCOUNT=$(shell aws sts get-caller-identity | jq -r '.Account')
CODE_DIR=mfl-scoring
VERSION=$(shell aws ecr get-login-password --region us-east-1 | docker login --username AWS \
  --password-stdin 287140326780.dkr.ecr.us-east-1.amazonaws.com 2>&1 > /dev/null && aws ecr describe-images \
  --region us-east-1 --output json --repository-name mfl-score \
  --query 'sort_by(imageDetails,& imagePushedAt)[-1].imageTags[0]' | jq . -r)
IMAGE_URI=${AWS_ACCOUNT}.dkr.ecr.us-east-1.amazonaws.com/mfl-score:${VERSION}
WEB_BUCKET=mfl.timkelsch.com

FUNCTION_NAME=$(shell aws lambda list-functions --output json --region us-east-1 | jq -r '.Functions[] | \
  select(.FunctionName | startswith("mfl-scoring")) | .FunctionName')
FUNCTION_VERSION_PROD=136
STACK_NAME=mfl-scoring
TEMPLATE_FILE=file://mfl-scoring.yaml
BOOTSTRAP_STACK_NAME=storage
BOOTSTRAP_TEMPLATE_FILE=file://bootstrap.yaml
MFL_UNCOUTH_DOMAIN=spankme.timismydaddy.com

export FUNCTION_NAME
export AWS_REGION
export AWS_ACCOUNT

createstack:
	aws cloudformation create-stack --stack-name ${STACK_NAME} --template-body ${TEMPLATE_FILE} \
		--capabilities CAPABILITY_IAM --parameters ParameterKey=DomainName,ParameterValue=${MFL_UNCOUTH_DOMAIN} \
		--region ${AWS_REGION}

updatestack:
	aws cloudformation update-stack --stack-name ${STACK_NAME} --template-body ${TEMPLATE_FILE} \
		--capabilities CAPABILITY_IAM --parameters ParameterKey=DomainName,ParameterValue=${MFL_UNCOUTH_DOMAIN} \
		--region ${AWS_REGION}

deletestack:
	aws cloudformation delete-stack --stack-name ${STACK_NAME} --region ${AWS_REGION}

createbootstrapstack:
	aws cloudformation create-stack --stack-name ${BOOTSTRAP_STACK_NAME} --template-body ${BOOTSTRAP_TEMPLATE_FILE} \
		--capabilities CAPABILITY_NAMED_IAM --region ${AWS_REGION}

updatebootstrapstack:
	aws cloudformation update-stack --stack-name ${BOOTSTRAP_STACK_NAME} --template-body ${BOOTSTRAP_TEMPLATE_FILE} \
		--capabilities CAPABILITY_NAMED_IAM --region ${AWS_REGION}

test:
	cd ${CODE_DIR} && go test -cover

push:
	./push.sh

updatelambda:
	aws lambda update-function-code --function-name ${FUNCTION_NAME} \
		--image-uri ${IMAGE_URI} --publish --region ${AWS_REGION}

updatestagealias:
	aws lambda update-alias --function-name "arn:aws:lambda:${AWS_REGION}:${AWS_ACCOUNT}:function:${FUNCTION_NAME}" \
		--function-version '$$LATEST' --name STAGE --region ${AWS_REGION}

updateprodalias:
	aws lambda update-alias --function-name "arn:aws:lambda:${AWS_REGION}:${AWS_ACCOUNT}:function:${FUNCTION_NAME}" \
		--function-version ${FUNCTION_VERSION_PROD} --name PROD --region ${AWS_REGION}

pushtostage: test build package push updatelambda updatestagealias

pushtoprod: test build package push updatelambda updateprodalias

promote:
	./scripts/promote_stage_to_prod.sh

build:
	docker build --platform linux/amd64 -t mfl-scoring-image:mod .

val:
	aws cloudformation validate-template --template-body ${TEMPLATE_FILE}

lint:
	cd ${CODE_DIR} && golangci-lint run -v -c ../.golangci.yml .

createwebstack:
	aws cloudformation create-stack --stack-name mfl-website --template-body file://website.yaml \
		--capabilities CAPABILITY_IAM --region ${AWS_REGION}

updatewebstack:
	aws cloudformation update-stack --stack-name mfl-website --template-body file://website.yaml \
		--capabilities CAPABILITY_IAM --region ${AWS_REGION}

deletewebstack:
	aws cloudformation delete-stack --stack-name mfl-website --region ${AWS_REGION}

pushwebartifacts:
	aws s3 sync web s3://${WEB_BUCKET} --cache-control "public, max-age=300"

pushstagewebartifacts:
	aws s3 sync web s3://${WEB_BUCKET}/stage/ --cache-control "no-cache"
