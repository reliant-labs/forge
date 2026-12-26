package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/pkg/dbquery"
	"github.com/reliant-labs/forge/pkg/queryapi"
)

var dbQueryComponentClient = func(cluster string) (kubernetes.Interface, error) {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: cluster}).ClientConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// The component is the only route when declared: an error must never fall
// through to credential reads or a port-forward.
func resolveDBQueryComponent(ctx context.Context, o dbQueryOptions, e *KCLEntities) (dbQueryTarget, error) {
	if o.addr != "" || o.sslmode != "" || o.appRole || o.allowWritableRole {
		return dbQueryTarget{}, exitCodeError{code: exitWrong, msg: "the query component owns the connection: --addr, --sslmode, --app-role and --allow-writable-role cannot override it"}
	}
	if e.ControlPlane != nil {
		return resolveDBQueryHosted(ctx, o, dbQueryScope{Env: o.env})
	}
	c := e.DataAccess.Component
	client, err := dbQueryComponentClient(c.Cluster)
	if err != nil {
		return dbQueryTarget{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("query component: %v", err)}
	}
	who, err := client.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return dbQueryTarget{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("query component identity: %v", err)}
	}
	member := ""
	if e.QueryComponent != nil {
		for name, subject := range e.QueryComponent.Members {
			matches := subject.Kind == "User" && subject.Name == who.Status.UserInfo.Username
			if subject.Kind == "ServiceAccount" {
				matches = who.Status.UserInfo.Username == "system:serviceaccount:"+subject.Namespace+":"+subject.Name
			}
			if subject.Kind == "Group" {
				for _, group := range who.Status.UserInfo.Groups {
					if group == subject.Name {
						matches = true
					}
				}
			}
			if matches {
				if member != "" {
					return dbQueryTarget{}, exitCodeError{code: exitWrong, msg: "query component identity matches multiple declared members"}
				}
				member = name
			}
		}
	}
	if member == "" {
		return dbQueryTarget{}, exitCodeError{code: exitWrong, msg: "query component identity is not a declared member"}
	}
	scope := dbQueryScope{Env: o.env, Database: o.database, Transport: "component", Policy: dbQueryPolicy(e)}
	return dbQueryTarget{scope: scope, kubeContext: c.Cluster, remote: func(ctx context.Context, sql string) (*dbquery.Result, *dbQueryAudit, string, error) {
		expiration := int64(600)
		token, err := client.CoreV1().ServiceAccounts(c.Namespace).CreateToken(ctx, queryapi.MemberServiceAccountPrefix+member, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{queryapi.Audience(e.Project, o.env)}, ExpirationSeconds: &expiration}}, metav1.CreateOptions{})
		if err != nil {
			return nil, nil, "", exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("query component token: %v", err)}
		}
		body, err := json.Marshal(queryapi.Request{Database: o.database, SQL: sql, MaxRows: o.maxRows, TimeoutMS: o.timeout.Milliseconds(), ConfirmEnv: o.confirmEnv, Reason: o.reason})
		if err != nil {
			return nil, nil, "", err
		}
		// HTTPS is between the API server and the Service; the local client uses
		// its ordinary, verified kube API transport and its existing identity.
		raw, err := client.CoreV1().RESTClient().Post().Namespace(c.Namespace).Resource("services").Name(fmt.Sprintf("https:%s:%d", c.Service, queryapi.Port)).SubResource("proxy").Suffix(queryapi.QueryPath).SetHeader(queryapi.TokenHeader, token.Status.Token).SetHeader("Content-Type", "application/json").Body(body).Timeout(o.timeout + 15*time.Second).DoRaw(ctx)
		if err != nil {
			var failure queryapi.Error
			if json.Unmarshal(raw, &failure) == nil && failure.Code != "" {
				return nil, nil, "", dbQueryCloudError(&cloud.Error{Code: failure.Code, Message: failure.Message})
			}
			return nil, nil, "", exitCodeError{code: exitUndetermined, msg: "query component request failed"}
		}
		var w wireQueryDatabase
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, nil, "", exitCodeError{code: exitUndetermined, msg: "query component returned an unreadable response"}
		}
		result, err := resultOfWire(w, o.maxRows)
		return result, &dbQueryAudit{ID: w.AuditID, SQLSHA256: w.SQLSHA256, Replica: w.Replica}, w.Database, err
	}}, nil
}
